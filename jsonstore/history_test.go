package jsonstore_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/checkpoint"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

func TestHistoryAndCheckpointCommitTogether(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.json")
	store, err := jsonstore.Open(path)
	check(t, err)
	ref := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	check(t, store.CreateWorkspace(ctx, ref.WorkspaceID))
	check(t, store.CreateAgent(ctx, ref, checkpoint.Checkpoint{State: checkpoint.Waiting}))
	_, err = store.Append(ctx, ref, protocol.Event{ID: "1", Kind: protocol.UserMessage})
	check(t, err)
	next := checkpoint.Checkpoint{State: checkpoint.Running, HistoryThrough: 1, ConsumedThrough: 1}
	messages := []protocol.Message{{Kind: protocol.UserMessage, EventID: "1", EventSeq: 1}}
	if _, err := store.Commit(ctx, ref, 2, next, messages); !errors.Is(err, protocol.ErrConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	pending, err := store.ReadAfter(ctx, ref, 0)
	check(t, err)
	if len(pending) != 1 {
		t.Fatalf("pending=%+v", pending)
	}
	empty, err := store.ReadHistory(ctx, ref, 0, 0)
	check(t, err)
	if len(empty) != 0 {
		t.Fatal("stale write appended history")
	}
	rev, err := store.Commit(ctx, ref, 1, next, messages)
	check(t, err)
	snapshot := modelcontext.Snapshot(store, ref, 1)
	next.HistoryThrough++
	if _, err := store.Commit(ctx, ref, rev, next, []protocol.Message{{Kind: protocol.Wait}}); err != nil {
		t.Fatal(err)
	}
	first, err := snapshot.ReadAfter(ctx, 0)
	check(t, err)
	if len(first) != 1 || first[0].Seq != 1 || first[0].EventID != "1" {
		t.Fatalf("snapshot not bounded: %+v", first)
	}
	store, err = jsonstore.Open(path)
	check(t, err)
	record, err := store.Load(ctx, ref)
	check(t, err)
	suffix, err := store.ReadHistory(ctx, ref, 1, record.Checkpoint.HistoryThrough)
	check(t, err)
	if record.Checkpoint.ConsumedThrough != 1 || len(suffix) != 1 || suffix[0].Seq != 2 || suffix[0].Kind != protocol.Wait {
		t.Fatalf("incorrect durable state: %+v, %+v", record, suffix)
	}
}

func TestOpenMigratesVersionOneHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	legacy := `{"version":1,"workspaces":{"w":{"a":{"revision":7,"checkpoint":{"state":"running","consumed_through":1,"messages":[{"kind":"user","event_id":"u","event_seq":1},{"kind":"assistant","payload":"hello"}],"model_state":{"response_id":"old","cursor":2},"deliveries":[{"id":"2","message":{"kind":"assistant","payload":"hello"}}]},"last_sequence":1}}}}`
	check(t, os.WriteFile(path, []byte(legacy), 0600))
	ref := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	for range 2 {
		store, err := jsonstore.Open(path)
		check(t, err)
		record, err := store.Load(t.Context(), ref)
		check(t, err)
		cp := record.Checkpoint
		entries, err := store.ReadHistory(t.Context(), ref, 0, cp.HistoryThrough)
		check(t, err)
		var state struct {
			Cursor     int
			ResponseID string `json:"response_id"`
		}
		check(t, json.Unmarshal(cp.ModelState, &state))
		if record.Revision != 7 || cp.HistoryThrough != 2 || len(cp.Deliveries) != 1 || cp.Deliveries[0].ID != "2" || state.Cursor != 2 || state.ResponseID != "old" || len(entries) != 2 || entries[1].Seq != 2 {
			t.Fatalf("migration lost state: %+v %+v %+v", record, entries, state)
		}
	}
	raw, err := os.ReadFile(path)
	check(t, err)
	if bytes.Contains(raw, []byte(`"messages"`)) || !bytes.Contains(raw, []byte(`"version": 2`)) {
		t.Fatalf("unexpected persisted migration: %s", raw)
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
