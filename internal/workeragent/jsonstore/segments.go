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
	Key     string      `json:"key"`
	Through history.Seq `json:"through"`
	Anchor  string      `json:"anchor,omitempty"`
}

type interval struct{ First, Last history.Seq }

type contextSnapshot struct {
	Through  history.Seq `json:"through"`
	Summary  string      `json:"summary"`
	Notes    string      `json:"notes,omitempty"`
	Retained []interval  `json:"retained,omitempty"`
	Model    string      `json:"model,omitempty"`
	Created  time.Time   `json:"created"`
}

type historyObject struct {
	Ref      protocol.AgentRef `json:"ref"`
	Version  int               `json:"version"`
	Entries  []history.Entry   `json:"entries,omitempty"`
	Snapshot *contextSnapshot  `json:"snapshot,omitempty"`
}

func (s *Store) objectPath(ws protocol.WorkspaceID, key string) string {
	return filepath.Join(s.workspace(ws), "history-"+key+".json")
}

func (s *Store) putObject(ctx context.Context, obj historyObject) (string, error) {
	obj.Version = 1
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
	if obj.Version != 1 || obj.Ref.WorkspaceID != ws {
		return obj, protocol.ErrInvalid
	}
	return obj, nil
}

func (r *record) sealedThrough() history.Seq {
	if len(r.Segments) == 0 {
		return 0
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
		key, err := s.putObject(ctx, historyObject{Ref: r.Ref, Entries: block})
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
		r.History = r.History[n:]
	}
	return nil
}

func (s *Store) snapshot(ctx context.Context, r *record, model string) error {
	if err := s.seal(ctx, r, true); err != nil {
		return err
	}
	cp := r.Checkpoint
	snap := contextSnapshot{Through: cp.HistoryThrough, Summary: cp.ContextSummary, Notes: cp.ContextNotes, Model: model, Created: time.Now().UTC()}
	start := history.Seq(1)
	for _, seq := range cp.ContextRemoved {
		if seq < start || seq > snap.Through {
			return protocol.ErrInvalid
		}
		if seq > start {
			snap.Retained = append(snap.Retained, interval{start, seq - 1})
		}
		start = seq + 1
	}
	if start <= snap.Through {
		snap.Retained = append(snap.Retained, interval{start, snap.Through})
	}
	key, err := s.putObject(ctx, historyObject{Ref: r.Ref, Snapshot: &snap})
	if err != nil {
		return err
	}
	ref := snapshotRef{Key: key, Through: snap.Through}
	for i := len(r.Segments) - 1; i >= 0; i-- {
		part := r.Segments[i]
		if n := len(part.Replies); n > 0 {
			ref.Anchor = replyID(protocol.AgentRef{WorkspaceID: r.Ref.WorkspaceID, AgentID: part.Owner}, part.Replies[n-1])
			break
		}
	}
	r.Snapshots = append(r.Snapshots, ref)
	return nil
}

// Older records have only their latest working memory. Its known safe upper bound
// is the committed history at migration, never an earlier inferred position.
func (s *Store) importSnapshot(ctx context.Context, r *record) error {
	cp := r.Checkpoint
	if len(r.Segments) == 0 && len(r.Snapshots) == 0 && (cp.ContextSummary != "" || len(cp.ContextRemoved) > 0) && cp.BranchThrough == 0 {
		return s.snapshot(ctx, r, "")
	}
	return nil
}

func (s *Store) ReadActiveHistory(ctx context.Context, ref protocol.AgentRef, after, through history.Seq, removed map[history.Seq]struct{}) ([]history.Entry, error) {
	r, err := s.load(ctx, ref)
	if err != nil {
		return nil, err
	}
	return s.rangeHistory(ctx, r, after, through, removed)
}

func (s *Store) rangeHistory(ctx context.Context, r *record, after, through history.Seq, removed map[history.Seq]struct{}) ([]history.Entry, error) {
	if r.BranchUnavailable {
		return nil, protocol.ErrNotFound
	}
	if after > through || through > r.Checkpoint.HistoryThrough {
		return nil, protocol.ErrInvalid
	}
	var out []history.Entry
	add := func(entries []history.Entry, owner protocol.AgentID) {
		for _, e := range entries {
			if _, skip := removed[e.Seq]; skip {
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
	i := sort.Search(len(r.Segments), func(i int) bool { return r.Segments[i].Through > after })
	for ; i < len(r.Segments) && after < through; i++ {
		part := r.Segments[i]
		start := history.Seq(0)
		if i > 0 {
			start = r.Segments[i-1].Through
		}
		end := min(through, part.Through)
		for after < end {
			if _, skip := removed[after+1]; !skip {
				break
			}
			after++
		}
		if after == end {
			continue
		}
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
