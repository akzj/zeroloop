package zeroloop_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/history"
)

func TestApplyActiveContext(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	seen := make(chan modelInput, 2)
	engine := newEngine(t, optionsFor(store, func(_ context.Context, input modelInput) (zeroloop.ModelOutput, error) {
		seen <- input
		return wait(), nil
	}))
	createAgent(t, engine, agent)

	// Seed history via a normal turn so HistoryThrough advances.
	post(t, engine, agent, zeroloop.Event{ID: "u1", Kind: zeroloop.UserMessage, Payload: json.RawMessage(`"one"`)})
	in1 := receive(t, seen)
	if in1.ContextSummary != "" || in1.ContextFrom != 0 {
		t.Fatalf("pre-compact context unexpected: %+v", in1.ModelInput)
	}
	awaitState(t, engine, agent, zeroloop.Waiting)

	post(t, engine, agent, zeroloop.Event{ID: "u2", Kind: zeroloop.UserMessage, Payload: json.RawMessage(`"two"`)})
	_ = receive(t, seen)
	awaitState(t, engine, agent, zeroloop.Waiting)

	record, err := store.Load(t.Context(), agent)
	if err != nil {
		t.Fatal(err)
	}
	if record.Checkpoint.HistoryThrough < 2 {
		t.Fatalf("history_through=%d status failure=%q", record.Checkpoint.HistoryThrough, record.Checkpoint.Failure)
	}
	from := history.Seq(2)
	if err := engine.ApplyActiveContext(t.Context(), agent, "## memory", from); err != nil {
		t.Fatal(err)
	}
	record, err = store.Load(t.Context(), agent)
	if err != nil {
		t.Fatal(err)
	}
	if record.Checkpoint.ContextSummary != "## memory" || record.Checkpoint.ContextFrom != from {
		t.Fatalf("checkpoint=%+v", record.Checkpoint)
	}
	if len(record.Checkpoint.ModelState) != 0 {
		t.Fatalf("model state should clear: %s", record.Checkpoint.ModelState)
	}

	post(t, engine, agent, zeroloop.Event{ID: "u3", Kind: zeroloop.UserMessage, Payload: json.RawMessage(`"three"`)})
	in3 := receive(t, seen)
	awaitState(t, engine, agent, zeroloop.Waiting)
	if in3.ContextSummary != "## memory" || in3.ContextFrom != from {
		t.Fatalf("model input context=%q from=%d", in3.ContextSummary, in3.ContextFrom)
	}

	if err := engine.ApplyActiveContext(t.Context(), agent, "", 0); err != nil {
		t.Fatal(err)
	}
	record, err = store.Load(t.Context(), agent)
	if err != nil {
		t.Fatal(err)
	}
	if record.Checkpoint.ContextSummary != "" || record.Checkpoint.ContextFrom != 0 {
		t.Fatalf("clear failed: %+v", record.Checkpoint)
	}
}
