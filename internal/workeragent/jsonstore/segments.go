package jsonstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

// Files are immutable. Only publication of the referencing agent record commits
// a segment or snapshot. A failed commit may leave an unreferenced object.
type segment struct {
	Key     string           `json:"key"`
	Through history.Seq      `json:"through"`
	Owner   protocol.AgentID `json:"owner"`
	Replies []history.Seq    `json:"replies,omitempty"`
}

type snapshotRef struct {
	Version uint64      `json:"context_version"`
	Derived bool        `json:"derived,omitempty"`
	Key     string      `json:"key"`
	Through history.Seq `json:"through"`
	Anchor  string      `json:"anchor,omitempty"`
}

type usagePoint struct {
	Through history.Seq        `json:"through"`
	Version uint64             `json:"context_version"`
	Usage   modelcontext.Usage `json:"usage"`
}

type contextSnapshot struct {
	Version  uint64         `json:"context_version"`
	Through  history.Seq    `json:"through"`
	Summary  string         `json:"summary"`
	Notes    string         `json:"notes,omitempty"`
	Retained history.Ranges `json:"retained_message_ids"`
	Model    string         `json:"model,omitempty"`
	Created  time.Time      `json:"created"`
}

type historyObject struct {
	SnapshotIndex []snapshotRef     `json:"snapshot_index,omitempty"`
	Index         []segment         `json:"index,omitempty"`
	Usage         []usagePoint      `json:"usage,omitempty"`
	Ref           protocol.AgentRef `json:"ref"`
	Version       int               `json:"version"`
	Entries       []history.Entry   `json:"entries,omitempty"`
	Snapshot      *contextSnapshot  `json:"snapshot,omitempty"`
}

func (s *Store) objectPath(ws protocol.WorkspaceID, key string) string {
	return filepath.Join(s.workspace(ws), "history-"+key+".json")
}

func (s *Store) putObject(ctx context.Context, obj historyObject) (string, error) {
	obj.Version = recordVersion
	raw, err := json.Marshal(obj)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	clear(raw)
	key := hex.EncodeToString(sum[:])
	path := s.objectPath(obj.Ref.WorkspaceID, key)
	if _, err = os.Stat(path); errors.Is(err, os.ErrNotExist) {
		err = s.write(ctx, string(obj.Ref.WorkspaceID), path, &obj)
	}
	return key, err
}

func (s *Store) object(ctx context.Context, ws protocol.WorkspaceID, key string) (historyObject, error) {
	var obj historyObject
	if _, err := hex.DecodeString(key); len(key) != 64 || err != nil {
		return obj, protocol.ErrInvalid
	}
	err := s.readFile(ctx, string(ws), s.objectPath(ws, key), &obj)
	if err != nil {
		return obj, storeError(err)
	}
	if obj.Version != recordVersion || obj.Ref.WorkspaceID != ws {
		return obj, protocol.ErrInvalid
	}
	return obj, nil
}

func (r *record) sealedThrough() history.Seq {
	if len(r.Segments) == 0 {
		return r.pageStart(len(r.Pages))
	}
	return r.Segments[len(r.Segments)-1].Through
}

func replyID(ref protocol.AgentRef, n history.Seq) string {
	return centerprotocol.ReplyID(string(ref.WorkspaceID), string(ref.AgentID), "user", strconv.FormatUint(uint64(n), 10))
}

func isReply(e history.Entry) bool {
	if e.Kind == protocol.AssistantMessage {
		return true
	}
	if e.Kind == protocol.ToolCall && e.ToolName == centerprotocol.ToolSendTo {
		var args struct{ ID string }
		return json.Unmarshal(e.Payload, &args) == nil && args.ID == "user"
	}
	return false
}

// Keep only a bounded active tail inline. Seal a partial segment at a context boundary.
func (s *Store) seal(ctx context.Context, r *record, force bool) error {
	for len(r.History) > 0 {
		n, size := 0, 0
		for n < len(r.History) && n < 64 && size < 512<<10 {
			size += len(r.History[n].Payload)
			n++
		}
		if !force && n < 64 && size < 512<<10 {
			break
		}
		block := r.History[:n]
		limit := sort.Search(len(r.UsageTail), func(i int) bool { return r.UsageTail[i].Through > block[n-1].Seq })
		key, err := s.putObject(ctx, historyObject{Ref: r.Ref, Entries: block, Usage: r.UsageTail[:limit]})
		if err != nil {
			return err
		}
		part := segment{Key: key, Owner: r.Ref.AgentID, Through: block[n-1].Seq}
		for _, e := range block {
			if isReply(e) {
				part.Replies = append(part.Replies, e.Seq)
			}
		}
		r.Segments = append(r.Segments, part)
		if err := s.freezePage(ctx, r); err != nil {
			return err
		}
		r.History = r.History[n:]
		r.UsageTail = r.UsageTail[limit:]
	}
	return nil
}

func (s *Store) snapshot(ctx context.Context, r *record, model string, derived bool) error {
	if err := s.seal(ctx, r, true); err != nil {
		return err
	}
	cp := r.Checkpoint
	snap := contextSnapshot{Version: cp.ContextVersion, Through: cp.HistoryThrough, Summary: cp.ContextSummary, Notes: cp.ContextNotes, Model: model, Created: time.Now().UTC()}
	if cp.SnapshotRef != nil && cp.SnapshotRef.Through != cp.HistoryThrough {
		return protocol.ErrInvalid
	}
	snap.Retained = cp.SnapshotRef.Active(cp.HistoryThrough)
	if !snap.Retained.Valid(cp.HistoryThrough) {
		return protocol.ErrInvalid
	}
	key, err := s.putObject(ctx, historyObject{Ref: r.Ref, Snapshot: &snap})
	if err != nil {
		return err
	}
	r.Checkpoint.SnapshotRef = &history.Selection{Key: key, Through: snap.Through, Retained: snap.Retained}
	ref := snapshotRef{Key: key, Through: snap.Through, Derived: derived, Version: snap.Version}
	ref.Anchor = r.anchor()
	return s.appendSnapshot(ctx, r, ref)
}

func (s *Store) ReadActiveHistory(ctx context.Context, ref protocol.AgentRef, after, through history.Seq, active history.Ranges) ([]history.Entry, error) {
	r, err := s.load(ctx, ref)
	if err != nil {
		return nil, err
	}
	return s.rangeHistory(ctx, r, after, through, active)
}

func (s *Store) rangeHistory(ctx context.Context, r *record, after, through history.Seq, active history.Ranges) ([]history.Entry, error) {
	if r.BranchUnavailable {
		return nil, protocol.ErrNotFound
	}
	if after > through || through > r.Checkpoint.HistoryThrough || !active.Valid(through) {
		return nil, protocol.ErrInvalid
	}
	var out []history.Entry
	add := func(entries []history.Entry, owner protocol.AgentID) {
		for _, e := range entries {
			if !active.Contains(e.Seq) {
				continue
			}
			if e.Kind == protocol.UserMessage && owner != r.Ref.AgentID && e.SourceAgent == "" {
				e.SourceAgent = owner
			}
			// Legacy send_to(user) was a visible reply. Project it as text in
			// descendants even when its tool result falls after the branch cut.
			if owner != r.Ref.AgentID && e.Kind == protocol.ToolCall && isReply(e) {
				var args struct{ Message string }
				if json.Unmarshal(e.Payload, &args) == nil && args.Message != "" {
					payload, _ := json.Marshal(args.Message)
					e.Message = protocol.Message{Kind: protocol.AssistantMessage, Phase: protocol.Commentary, Payload: payload, At: e.At}
				}
			}
			out = append(out, e)
		}
	}
	// Seek to the next retained ID. A page containing no selected IDs
	// never needs to be opened, even across a continuation cursor.
	var cursor segmentCursor
	for after < through {
		for len(active) > 0 && active[0].Last <= after {
			active = active[1:]
		}
		if len(active) == 0 {
			return out, nil
		}
		after = max(after, active[0].First-1)
		if after >= r.sealedThrough() {
			break
		}
		part, start, err := cursor.find(ctx, s, r, after)
		if err != nil {
			return nil, err
		}
		end := min(through, part.Through)
		obj, err := s.object(ctx, r.Ref.WorkspaceID, part.Key)
		if err != nil {
			return nil, err
		}
		if obj.Ref.AgentID != part.Owner || start > after || part.Through-start != history.Seq(len(obj.Entries)) || len(obj.Entries) == 0 || obj.Entries[0].Seq != start+1 || obj.Entries[len(obj.Entries)-1].Seq != part.Through {
			return nil, protocol.ErrInvalid
		}
		add(obj.Entries[after-start:end-start], part.Owner)
		after = end
	}
	if after < through {
		start := r.sealedThrough()
		add(r.History[after-start:through-start], r.Ref.AgentID)
	}
	return out, nil
}

// Resolve only the chosen snapshot. The immutable prefix does not depend
// on availability of earlier snapshot objects.
func (s *Store) resolveSnapshot(ctx context.Context, r *record) error {
	cp := &r.Checkpoint
	view := cp.SnapshotRef
	if view == nil {
		return nil
	}
	obj, err := s.object(ctx, r.Ref.WorkspaceID, view.Key)
	if err != nil {
		return err
	}
	snap := obj.Snapshot
	if snap == nil || snap.Version != cp.ContextVersion || snap.Through != view.Through || !snap.Retained.Valid(snap.Through) {
		return protocol.ErrInvalid
	}
	view.Retained = snap.Retained
	cp.ContextSummary = snap.Summary
	cp.ContextNotes = snap.Notes
	return nil
}
