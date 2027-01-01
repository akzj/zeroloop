package jsonstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"sort"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

// Fork keeps original history sequence numbers. The child owns no parent
// deliveries, mailbox cursors, pending jobs, provider state or billing records.
func (s *Store) Fork(ctx context.Context, ref protocol.AgentRef, parent protocol.AgentID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ref.AgentID == parent || parent == "" || id == "" {
		return protocol.ErrInvalid
	}
	path := s.agentPath(ref)
	if _, err := os.Stat(path); err == nil {
		return protocol.ErrExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	source := protocol.AgentRef{WorkspaceID: ref.WorkspaceID, AgentID: parent}
	src, err := s.read(ctx, source)
	if err != nil {
		return err
	}
	if src.BranchUnavailable {
		return protocol.ErrNotFound
	}
	// Freezing the mutable tail changes only storage, not the logical revision.
	if len(src.History) > 0 {
		if err = s.seal(ctx, src, true); err != nil {
			return err
		}
		if err = s.write(ctx, string(source.WorkspaceID), s.agentPath(source), src); err != nil {
			return err
		}
	}
	page, parts, target, err := s.branchPage(ctx, src, id)
	if err != nil {
		return err
	}
	child := &record{Format: recordVersion, Ref: ref, AgentRecord: checkpoint.AgentRecord{Revision: 1}}
	child.Pages = src.Pages[:page:page]
	cp := &child.Checkpoint
	cp.State = checkpoint.Idle
	cp.HistoryThrough = target
	cp.LastModelInputThrough = target
	var samples []usagePoint
	for _, part := range parts {
		if part.Through >= target {
			obj, err := s.object(ctx, ref.WorkspaceID, part.Key)
			if err != nil {
				return err
			}
			start := child.sealedThrough()
			if obj.Ref != source || part.Through-start != history.Seq(len(obj.Entries)) || obj.Entries[0].Seq != start+1 || obj.Entries[target-start-1].Seq != target {
				return protocol.ErrInvalid
			}
			samples = obj.Usage[:sort.Search(len(obj.Usage), func(i int) bool { return obj.Usage[i].Through > target })]
			if part.Through > target {
				// Never reference a segment containing later messages or usage.
				prefix := obj.Entries[:target-start]
				key, err := s.putObject(ctx, historyObject{Ref: source, Entries: prefix, Usage: samples})
				if err != nil {
					return err
				}
				part.Key = key
				part.Through = target
				part.Replies = part.Replies[:sort.Search(len(part.Replies), func(i int) bool { return part.Replies[i] > target })]
			}
		}
		child.Segments = append(child.Segments, part)
		if part.Through == target {
			break
		}
	}
	if len(child.Segments) == pageSize && page < len(src.Pages) && src.Pages[page].Through == target {
		child.Pages = src.Pages[: page+1 : page+1]
		child.Segments = nil
	} else if err := s.freezePage(ctx, child); err != nil {
		return err
	}
	// A snapshot made after the chosen reply is not part of its causal past.
	if err := s.forkSnapshots(ctx, src, child, target); err != nil {
		return err
	}
	// Only an exact, same-snapshot measurement is eligible. This is a
	// context sample, never a new usage charge or a provider continuation.
	if n := len(samples); n > 0 {
		point := samples[n-1]
		if point.Through == target && point.Version == cp.ContextVersion {
			cp.ContextUsage = &point.Usage
		}
	}
	active := cp.SnapshotRef.Active(target)
	entries, err := s.rangeHistory(ctx, child, 0, target, active)
	if err != nil {
		return err
	}
	omitted := make(map[history.Seq]struct{})
	filterBranch(entries, omitted)
	extra := make([]history.Seq, 0, len(omitted))
	for seq := range omitted {
		extra = append(extra, seq)
	}
	if len(extra) > 0 {
		// Pin a sanitized view for descendants, without reporting a model compaction.
		cp.SnapshotRef = &history.Selection{Through: target, Retained: active.Without(extra)}
		if err := s.snapshot(ctx, child, "", true); err != nil {
			return err
		}
	}
	return s.write(ctx, string(ref.WorkspaceID), path, child)
}

// Preserve complete tool pairs as context only. A result or call straddling
// a cut cannot be sent alone. Never replay scheduler notifications.
func filterBranch(entries []history.Entry, omit map[history.Seq]struct{}) {
	pending := map[string]history.Seq{}
	for _, e := range entries {
		switch e.Kind {
		case protocol.ToolCall:
			omit[e.Seq] = struct{}{}
			if e.CallID != "" {
				pending[e.CallID] = e.Seq
			}
		case protocol.ToolResult:
			if seq, ok := pending[e.CallID]; ok {
				delete(omit, seq)
				delete(pending, e.CallID)
			} else {
				omit[e.Seq] = struct{}{}
			}
		case protocol.ExternalEvent:
			var event struct{ Type string }
			if json.Unmarshal(e.Payload, &event) != nil || event.Type != "recv_from" {
				omit[e.Seq] = struct{}{}
			}
		}
	}
}
