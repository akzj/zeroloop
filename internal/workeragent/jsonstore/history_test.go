package jsonstore_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

func TestHistoryAndCheckpointCommitTogether(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.json")
	store, err := jsonstore.Open(path)
	check(t, err)
	ref := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	check(t, store.CreateWorkspace(ctx, ref.WorkspaceID))
	check(t, store.CreateAgent(ctx, ref, checkpoint.Checkpoint{State: checkpoint.Idle}))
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
	snapshot := modelcontext.Snapshot(store, ref, 1, nil)
	next.HistoryThrough++
	if _, err := store.Commit(ctx, ref, rev, next, []protocol.Message{{Kind: protocol.LegacyWait}}); err != nil {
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
	if record.Checkpoint.ConsumedThrough != 1 || len(suffix) != 1 || suffix[0].Seq != 2 || suffix[0].Kind != protocol.LegacyWait {
		t.Fatalf("incorrect durable state: %+v, %+v", record, suffix)
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
