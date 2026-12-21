package zeroloop_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

func TestApplyActiveContext(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	seen := make(chan modelInput, 2)
	engine := newEngine(t, optionsFor(store, func(_ context.Context, input modelInput) (zeroloop.ModelOutput, error) {
		seen <- input
		out := wait()
		out.Usage = &modelcontext.Usage{TotalTokens: int64(input.History.Through()) * 100}
		return out, nil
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
	if status := awaitState(t, engine, agent, zeroloop.Waiting); status.ContextFrom != 0 || status.ContextUsage == nil {
		t.Fatalf("pre-compact status = %+v", status)
	}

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

	if status := awaitState(t, engine, agent, zeroloop.Waiting); status.ContextFrom != from || status.ContextUsage != nil {
		t.Fatalf("compressed context should be visible without its old usage: %+v", status)
	}

	post(t, engine, agent, zeroloop.Event{ID: "u3", Kind: zeroloop.UserMessage, Payload: json.RawMessage(`"three"`)})
	in3 := receive(t, seen)
	if status := awaitState(t, engine, agent, zeroloop.Waiting); status.ContextFrom != from || status.ContextUsage == nil || status.ContextUsage.TotalTokens != int64(in3.History.Through())*100 {
		t.Fatalf("compressed context should pick up newly measured usage: %+v", status)
	}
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
	if status := awaitState(t, engine, agent, zeroloop.Waiting); status.ContextFrom != 0 || status.ContextUsage != nil {
		t.Fatalf("reset context still reports a compression boundary or usage: %+v", status)
	}
}

func TestContextUpdateAtWaitBoundary(t *testing.T) {
	for _, action := range []string{"apply", "stop"} {
		t.Run(action, func(t *testing.T) {
			store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
			entered := make(chan zeroloop.ModelInput, 1)
			release := make(chan struct{})
			applied := make(chan error, 1)
			options := optionsFor(store, func(_ context.Context, _ modelInput) (zeroloop.ModelOutput, error) {
				out := wait()
				out.Usage = &modelcontext.Usage{TotalTokens: 850_000}
				out.ModelState = json.RawMessage(`{"cursor":"old"}`)
				return out, nil
			})
			states := make(chan protocol.AgentStateChange, 8)
			options.OnStateChange = func(update protocol.AgentStateChange) {
				select {
				case states <- update:
				default:
				}
			}
			wantLive := func(state protocol.AgentState) {
				t.Helper()
				if got := receive(t, states); got.AgentRef != agent || got.State != state {
					t.Fatalf("live state %+v, want %s", got, state)
				}
			}
			options.UpdateContext = func(ctx context.Context, in zeroloop.ModelInput, _ *modelcontext.Usage, apply func(string, history.Seq) error) {
				zeroloop.SetCompacting(ctx, true)
				entered <- in
				select {
				case <-release:
				case <-ctx.Done():
				}
				applied <- apply("memory", 2)
			}
			engine := newEngine(t, options)
			createAgent(t, engine, agent)
			post(t, engine, agent, zeroloop.Event{ID: "u", Kind: zeroloop.UserMessage})
			if in := receive(t, entered); in.History.Through() != 2 {
				t.Fatalf("snapshot did not include the wait output")
			}
			wantLive(protocol.AgentRunning)
			wantLive(protocol.AgentCompacting)
			awaitState(t, engine, agent, zeroloop.Running)
			wantState := zeroloop.Waiting
			if action == "stop" {
				wantState = zeroloop.Stopped
				if err := engine.Stop(t.Context(), agent); err != nil {
					t.Fatal(err)
				}
			}
			close(release)
			err := receive(t, applied)
			awaitState(t, engine, agent, wantState)
			if action == "stop" {
				wantLive(protocol.AgentStopped)
				select {
				case extra := <-states:
					t.Fatalf("unexpected state after stop: %+v", extra)
				default:
				}
			} else {
				wantLive(protocol.AgentRunning)
				wantLive(protocol.AgentWaiting)
			}
			record, loadErr := store.Load(t.Context(), agent)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			cp := record.Checkpoint
			if action == "stop" {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, zeroloop.ErrInvalidState) {
					t.Fatalf("stopped update = %v", err)
				}
				if cp.ContextFrom != 0 {
					t.Fatal("stopped update committed")
				}
			} else if err != nil || cp.ContextFrom != 2 || len(cp.ModelState) != 0 || cp.ContextUsage != nil {
				t.Fatalf("context update not committed before waiting: %+v, %v", cp, err)
			}
		})
	}
}
