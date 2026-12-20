package jsonstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/checkpoint"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

func TestStatusIndexTracksAppendAndCommit(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "agent.json")
	ref := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	store := openStatusStore(t, path, ref)
	assertStatus := func(wantState checkpoint.State, wantRevision protocol.Revision, wantConsumed protocol.EventSeq, wantPending int) checkpoint.Status {
		t.Helper()
		view, consumed, err := store.ReadCheckpointStatus(ctx, ref)
		check(t, err)
		pending, err := store.PendingCount(ctx, ref, consumed)
		check(t, err)
		if view.State != wantState || view.Revision != wantRevision || consumed != wantConsumed || pending != wantPending {
			t.Fatalf("status=%+v consumed=%d pending=%d", view, consumed, pending)
		}
		return view
	}
	assertStatus(checkpoint.Waiting, 1, 0, 0)
	for _, id := range []string{"one", "two"} {
		_, err := store.Append(ctx, ref, protocol.Event{Kind: protocol.UserMessage, ID: id})
		check(t, err)
	}
	assertStatus(checkpoint.Waiting, 1, 0, 2)

	hits := int64(7)
	cp := checkpoint.Checkpoint{
		State: checkpoint.Running, ConsumedThrough: 1, HistoryThrough: 1,
		ContextUsage: &modelcontext.Usage{InputTokens: 10, CachedTokens: &hits},
	}
	msg := protocol.Message{Kind: protocol.UserMessage, EventID: "one", EventSeq: 1}
	if _, err := store.Commit(ctx, ref, 999, cp, []protocol.Message{msg}); !errors.Is(err, protocol.ErrConflict) {
		t.Fatalf("stale commit: %v", err)
	}
	assertStatus(checkpoint.Waiting, 1, 0, 2)
	_, err := store.Commit(ctx, ref, 1, cp, []protocol.Message{msg})
	check(t, err)

	// Both values passed into a commit and returned to observers are owned
	// by the caller; neither may mutate the cached polling view.
	cp.ContextUsage.InputTokens = 99
	hits = 99
	view := assertStatus(checkpoint.Running, 2, 1, 1)
	if view.ContextUsage.InputTokens != 10 || *view.ContextUsage.CachedTokens != 7 {
		t.Fatalf("commit input aliases status index: %+v", view.ContextUsage)
	}
	view.ContextUsage.InputTokens = 0
	*view.ContextUsage.CachedTokens = 0
	view = assertStatus(checkpoint.Running, 2, 1, 1)
	if view.ContextUsage.InputTokens != 10 || *view.ContextUsage.CachedTokens != 7 {
		t.Fatalf("status output aliases status index: %+v", view.ContextUsage)
	}
	for _, after := range []protocol.EventSeq{0, 1, 2, 3} {
		want, err := store.ReadAfter(ctx, ref, after)
		check(t, err)
		got, err := store.PendingCount(ctx, ref, after)
		check(t, err)
		if got != len(want) {
			t.Fatalf("after %d: count=%d, ReadAfter returned %d events", after, got, len(want))
		}
	}
}

func TestStatusIndexRefreshesAfterFileReplacement(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.json")
	ref := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	store := openStatusStore(t, path, ref)
	otherPath := filepath.Join(dir, "replacement.json")
	other := openStatusStore(t, otherPath, ref)
	_, err := other.Commit(ctx, ref, 1, checkpoint.Checkpoint{State: checkpoint.Stopped}, nil)
	check(t, err)

	check(t, os.Rename(otherPath, path))
	view, _, err := store.ReadCheckpointStatus(ctx, ref)
	check(t, err)
	if view.State != checkpoint.Stopped || view.Revision != 2 {
		t.Fatalf("stale view after replacement: %+v", view)
	}
	check(t, os.Remove(path))
	if _, _, err := store.ReadCheckpointStatus(ctx, ref); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("status after removing file: %v", err)
	}
}

func openStatusStore(t testing.TB, path string, ref protocol.AgentRef) *jsonstore.Store {
	t.Helper()
	store, err := jsonstore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkspace(t.Context(), ref.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAgent(t.Context(), ref, checkpoint.Checkpoint{State: checkpoint.Waiting}); err != nil {
		t.Fatal(err)
	}
	return store
}

func BenchmarkStatusPolling(b *testing.B) {
	ctx := context.Background()
	ref := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	store := openStatusStore(b, filepath.Join(b.TempDir(), "agent.json"), ref)
	large := json.RawMessage(`"` + strings.Repeat("x", 2<<20) + `"`)
	if _, err := store.Commit(ctx, ref, 1, checkpoint.Checkpoint{
		State: checkpoint.Waiting, LastExchange: &checkpoint.ModelExchange{Response: large},
	}, nil); err != nil {
		b.Fatal(err)
	}
	b.Run("full-record", func(b *testing.B) {
		for b.Loop() {
			rec, err := store.Load(ctx, ref)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := store.ReadAfter(ctx, ref, rec.Checkpoint.ConsumedThrough); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("status-index", func(b *testing.B) {
		for b.Loop() {
			_, consumed, err := store.ReadCheckpointStatus(ctx, ref)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := store.PendingCount(ctx, ref, consumed); err != nil {
				b.Fatal(err)
			}
		}
	})
}
