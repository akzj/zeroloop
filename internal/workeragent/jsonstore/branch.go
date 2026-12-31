package jsonstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sort"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

// Fork keeps original history sequence numbers. The child owns no parent
// deliveries, mailbox cursors, pending jobs, provider state or usage records.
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
		if err = s.importSnapshot(ctx, src); err != nil {
			return err
		}
		if err = s.seal(ctx, src, true); err != nil {
			return err
		}
		if err = s.write(ctx, string(source.WorkspaceID), s.agentPath(source), src); err != nil {
			return err
		}
	}
	var target history.Seq
	for _, part := range src.Segments {
		if part.Owner != parent {
			continue
		}
		for _, seq := range part.Replies {
			if seq <= part.Through && replyID(source, seq) == id {
				target = seq
				break
			}
		}
		if target != 0 {
			break
		}
	}
	if target == 0 {
		return protocol.ErrNotFound
	}
	child := &record{Ref: ref, AgentRecord: checkpoint.AgentRecord{Revision: 1}}
	cp := &child.Checkpoint
	cp.State = checkpoint.Idle
	cp.HistoryThrough = target
	cp.LastModelInputThrough = target
	cp.BranchThrough = target
	for _, part := range src.Segments {
		if part.Through > target {
			// Never give a child a reference to a segment containing later messages.
			prefix, err := s.rangeHistory(ctx, src, child.sealedThrough(), target, nil)
			if err != nil {
				return err
			}
			key, err := s.putObject(ctx, historyObject{Ref: source, Entries: prefix})
			if err != nil {
				return err
			}
			part.Key = key
			part.Through = target
			part.Replies = part.Replies[:sort.Search(len(part.Replies), func(i int) bool { return part.Replies[i] > target })]
		}
		child.Segments = append(child.Segments, part)
		if part.Through == target {
			break
		}
	}
	// A snapshot made after the chosen reply is not part of its causal past.
	n := sort.Search(len(src.Snapshots), func(i int) bool { return src.Snapshots[i].Through >= target })
	child.Snapshots = src.Snapshots[:n]
	omitted := map[history.Seq]struct{}{}
	if n > 0 {
		boundary := src.Snapshots[n-1]
		obj, err := s.object(ctx, ref.WorkspaceID, boundary.Key)
		if err != nil {
			return err
		}
		snap := obj.Snapshot
		if snap == nil || snap.Through != boundary.Through {
			return protocol.ErrInvalid
		}
		cp.ContextSummary = snap.Summary
		cp.ContextNotes = snap.Notes
		cursor := history.Seq(1)
		for _, span := range snap.Retained {
			if span.First < cursor || span.Last < span.First || span.Last > snap.Through {
				return protocol.ErrInvalid
			}
			for ; cursor < span.First; cursor++ {
				omitted[cursor] = struct{}{}
			}
			cursor = span.Last + 1
		}
		for ; cursor <= snap.Through; cursor++ {
			omitted[cursor] = struct{}{}
		}
	}
	entries, err := s.rangeHistory(ctx, child, 0, target, omitted)
	if err != nil {
		return err
	}
	filterBranch(entries, omitted)
	for seq := range omitted {
		cp.ContextRemoved = append(cp.ContextRemoved, seq)
	}
	slices.Sort(cp.ContextRemoved)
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
