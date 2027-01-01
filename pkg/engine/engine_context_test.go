package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

func TestApplyActiveContext(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	seen := make(chan modelInput, 2)
	eng := newEngine(t, optionsFor(store, func(_ context.Context, input modelInput) (engine.ModelOutput, error) {
		seen <- input
		out := output(engine.Message{Kind: engine.AssistantMessage, Payload: json.RawMessage(`"done"`)})
		out.Usage = &modelcontext.Usage{TotalTokens: int64(input.History.Through()) * 100}
		return out, nil
	}))
	createAgent(t, eng, agent)

	// Seed history via a normal turn so HistoryThrough advances.
	post(t, eng, agent, engine.Event{ID: "u1", Kind: engine.UserMessage, Payload: json.RawMessage(`"one"`)})
	in1 := receive(t, seen)
	if in1.ContextSummary != "" {
		t.Fatalf("pre-compact context unexpected: %+v", in1.ModelInput)
	}
	awaitState(t, eng, agent, engine.Idle)

	post(t, eng, agent, engine.Event{ID: "u2", Kind: engine.UserMessage, Payload: json.RawMessage(`"two"`)})
	_ = receive(t, seen)
	if status := awaitState(t, eng, agent, engine.Idle); status.ContextVersion != 0 || status.ContextUsage == nil {
		t.Fatalf("pre-compact status = %+v", status)
	}

	record, err := store.Load(t.Context(), agent)
	if err != nil {
		t.Fatal(err)
	}
	if record.Checkpoint.HistoryThrough < 2 {
		t.Fatalf("history_through=%d status failure=%q", record.Checkpoint.HistoryThrough, record.Checkpoint.Failure)
	}
	removed := []history.Seq{1, 3}
	if err := eng.ApplyActiveContext(t.Context(), agent, "## memory", removed); err != nil {
		t.Fatal(err)
	}
	record, err = store.Load(t.Context(), agent)
	if err != nil {
		t.Fatal(err)
	}
	if record.Checkpoint.ContextSummary != "## memory" || !slices.Equal(record.Checkpoint.SnapshotRef.Retained, history.Ranges{{First: 2, Last: 2}, {First: 4, Last: 4}}) {
		t.Fatalf("checkpoint=%+v", record.Checkpoint)
	}
	if len(record.Checkpoint.ModelState) != 0 {
		t.Fatalf("model state should clear: %s", record.Checkpoint.ModelState)
	}

	if status := awaitState(t, eng, agent, engine.Idle); status.ContextVersion != 1 || status.ContextUsage != nil {
		t.Fatalf("compressed context should be visible without its old usage: %+v", status)
	}

	post(t, eng, agent, engine.Event{ID: "u3", Kind: engine.UserMessage, Payload: json.RawMessage(`"three"`)})
	in3 := receive(t, seen)
	if status := awaitState(t, eng, agent, engine.Idle); status.ContextVersion != 1 || status.ContextUsage == nil || status.ContextUsage.TotalTokens != int64(in3.History.Through())*100 {
		t.Fatalf("compressed context should pick up newly measured usage: %+v", status)
	}
	active, err := in3.History.ReadAfter(t.Context(), 0)
	if err != nil || in3.ContextSummary != "## memory" || len(active) < 2 || active[0].Seq != 2 || active[1].Seq != 4 {
		t.Fatalf("model view did not preserve the gaps: %+v (%v)", active, err)
	}
	raw, err := store.ReadHistory(t.Context(), agent, 0, in3.History.Through())
	if err != nil || len(raw) != len(active)+2 || raw[0].Seq != 1 || raw[2].Seq != 3 {
		t.Fatalf("raw history was changed: %+v (%v)", raw, err)
	}

	// Drop a surviving item on the next pass. The previous gaps must stay
	// absent, and the new tail must be included even on a summary-only pass.
	must(t, eng.ApplyActiveContext(t.Context(), agent, "second", []history.Seq{2}))
	must(t, eng.ApplyActiveContext(t.Context(), agent, "third", nil))
	latest, err := store.Load(t.Context(), agent)
	must(t, err)
	if latest.Checkpoint.ContextSummary != "third" || !slices.Equal(latest.Checkpoint.SnapshotRef.Retained, history.Ranges{{First: 4, Last: 6}}) {
		t.Fatalf("unexpected selection: %+v", latest.Checkpoint.SnapshotRef)
	}
	if err := eng.ApplyActiveContext(t.Context(), agent, "", nil); err != nil {
		t.Fatal(err)
	}
	record, err = store.Load(t.Context(), agent)
	if err != nil {
		t.Fatal(err)
	}
	if record.Checkpoint.ContextSummary != "" || !slices.Equal(record.Checkpoint.SnapshotRef.Retained, history.Ranges{{First: 1, Last: record.Checkpoint.HistoryThrough}}) {
		t.Fatalf("clear failed: %+v", record.Checkpoint)
	}
	if status := awaitState(t, eng, agent, engine.Idle); status.ContextVersion != 4 || status.ContextUsage != nil {
		t.Fatalf("reset context still reports a compression boundary or usage: %+v", status)
	}
}

func TestContextUpdateUsesFixedInputBeforeModel(t *testing.T) {
	for _, action := range []string{"apply", "stop"} {
		t.Run(action, func(t *testing.T) {
			store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
			seen := make(chan modelInput, 3)
			entered := make(chan engine.ModelInput, 1)
			release := make(chan struct{})
			applied := make(chan error, 1)
			rejected := make(chan error, 1)
			calls := 0
			options := optionsFor(store, func(_ context.Context, input modelInput) (engine.ModelOutput, error) {
				calls++
				out := output(engine.Message{Kind: engine.AssistantMessage, Payload: json.RawMessage(`"done"`)})
				out.ModelState = json.RawMessage(`{"cursor":"sample"}`)
				if calls == 1 {
					out.Usage = &modelcontext.Usage{TotalTokens: 850_000}
				}
				seen <- input
				return out, nil
			})
			states := make(chan protocol.AgentStateChange, 16)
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
			options.UpdateContext = func(ctx context.Context, in engine.ModelInput, _ *modelcontext.Usage, apply func(string, []history.Seq) error) {
				engine.SetCompacting(ctx, true)
				entered <- in
				select {
				case <-release:
				case <-ctx.Done():
				}
				rejected <- apply("invalid", []history.Seq{1, 3})
				applied <- apply("memory", []history.Seq{1})
			}
			eng := newEngine(t, options)
			createAgent(t, eng, agent)
			post(t, eng, agent, engine.Event{ID: "u1", Kind: engine.UserMessage})
			_ = receive(t, seen)
			awaitState(t, eng, agent, engine.Idle)
			wantLive(protocol.AgentThinking)
			wantLive(protocol.AgentResponding)
			wantLive(protocol.AgentIdle)

			post(t, eng, agent, engine.Event{ID: "u2", Kind: engine.ExternalEvent})
			if in := receive(t, entered); in.History.Through() != 3 || in.LastModelInputThrough != 1 || string(in.ModelState) != `{"cursor":"sample"}` {
				t.Fatalf("wrong input boundary: through=%d last=%d", in.History.Through(), in.LastModelInputThrough)
			}
			wantLive(protocol.AgentThinking)
			wantLive(protocol.AgentCompacting)
			if action == "stop" {
				if err := eng.Stop(t.Context(), agent); err != nil {
					t.Fatal(err)
				}
				close(release)
				err := receive(t, applied)
				awaitState(t, eng, agent, engine.Stopped)
				if !errors.Is(err, context.Canceled) && !errors.Is(err, engine.ErrInvalidState) {
					t.Fatalf("stopped update = %v", err)
				}
				wantLive(protocol.AgentStopped)
				record, err := store.Load(t.Context(), agent)
				if err != nil || record.Checkpoint.SnapshotRef != nil || record.Checkpoint.LastModelInputThrough != 1 {
					t.Fatalf("stopped input was acknowledged: %+v, %v", record.Checkpoint, err)
				}
				return
			}

			post(t, eng, agent, engine.Event{ID: "u3", Kind: engine.UserMessage})
			close(release)
			if err := receive(t, rejected); !errors.Is(err, engine.ErrInvalid) {
				t.Fatalf("accepted removal of new input: %v", err)
			}
			if err := receive(t, applied); err != nil {
				t.Fatal(err)
			}
			second := receive(t, seen)
			if second.ContextSummary != "memory" || len(second.ModelState) != 0 || second.History.Through() != 3 || second.LastModelInputThrough != 1 {
				t.Fatalf("unexpected input after compacting: %+v", second.ModelInput)
			}
			secondEntries, err := second.History.ReadAfter(t.Context(), 0)
			if err != nil || len(secondEntries) != 2 || secondEntries[1].EventID != "u2" {
				t.Fatalf("wrong retained entries: %+v (%v)", secondEntries, err)
			}
			third := receive(t, seen)
			thirdEntries, err := third.History.ReadAfter(t.Context(), second.History.Through())
			if err != nil || string(third.ModelState) != `{"cursor":"sample"}` || len(thirdEntries) != 2 || thirdEntries[1].EventID != "u3" || third.LastModelInputThrough != 3 {
				t.Fatalf("mailbox event missed next batch: %+v (%v)", thirdEntries, err)
			}
			awaitState(t, eng, agent, engine.Idle)
			wantLive(protocol.AgentThinking)
			record, err := store.Load(t.Context(), agent)
			if err != nil || !slices.Equal(record.Checkpoint.SnapshotRef.Retained, history.Ranges{{First: 2, Last: 3}}) || record.Checkpoint.LastModelInputThrough != third.History.Through() {
				t.Fatalf("wrong checkpoint: %+v (%v)", record.Checkpoint, err)
			}
		})
	}
}

func TestFailedModelInputRemainsProtectedAfterRestart(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	calls := 0
	primed := make(chan struct{}, 1)
	tried := make(chan struct{}, 1)
	first := newEngine(t, optionsFor(store, func(_ context.Context, _ modelInput) (engine.ModelOutput, error) {
		calls++
		if calls == 2 {
			tried <- struct{}{}
			return engine.ModelOutput{}, errors.New("fixture model failed")
		}
		primed <- struct{}{}
		out := output(engine.Message{Kind: engine.AssistantMessage, Payload: json.RawMessage(`"done"`)})
		out.Usage = &modelcontext.Usage{TotalTokens: 850_000}
		return out, nil
	}))
	createAgent(t, first, agent)
	post(t, first, agent, engine.Event{ID: "u1", Kind: engine.UserMessage})
	_ = receive(t, primed)
	awaitState(t, first, agent, engine.Idle)
	post(t, first, agent, engine.Event{ID: "u2", Kind: engine.UserMessage})
	_ = receive(t, tried)
	awaitFailure(t, first, agent)
	record, err := store.Load(t.Context(), agent)
	if err != nil || record.Checkpoint.ConsumedThrough != 2 || record.Checkpoint.LastModelInputThrough != 1 {
		t.Fatalf("failure acknowledged model input: %+v (%v)", record.Checkpoint, err)
	}
	if err := first.Close(t.Context()); err != nil {
		t.Fatal(err)
	}

	seen := make(chan modelInput, 1)
	rejected := make(chan error, 1)
	options := optionsFor(store, func(_ context.Context, input modelInput) (engine.ModelOutput, error) {
		seen <- input
		return output(engine.Message{Kind: engine.AssistantMessage, Payload: json.RawMessage(`"done"`)}), nil
	})
	options.UpdateContext = func(_ context.Context, _ engine.ModelInput, _ *modelcontext.Usage, apply func(string, []history.Seq) error) {
		rejected <- apply("should not apply", []history.Seq{3})
	}
	resumed := newEngine(t, options)
	if err := resumed.Resume(t.Context(), agent); err != nil {
		t.Fatal(err)
	}
	if err := receive(t, rejected); !errors.Is(err, engine.ErrInvalid) {
		t.Fatalf("could remove failed input after restart: %v", err)
	}
	input := receive(t, seen)
	entries, err := input.History.ReadAfter(t.Context(), input.LastModelInputThrough)
	if err != nil || len(entries) != 2 || entries[1].EventID != "u2" || input.ContextSummary != "" {
		t.Fatalf("failed input did not reach next model request: %+v (%v)", entries, err)
	}
	awaitState(t, resumed, agent, engine.Idle)
	record, err = store.Load(t.Context(), agent)
	if err != nil || record.Checkpoint.LastModelInputThrough != 3 {
		t.Fatalf("successful retry did not advance input boundary: %+v (%v)", record.Checkpoint, err)
	}
}

func TestManualCompactAtBoundary(t *testing.T) {
	for _, mode := range []string{"idle", "running", "wait", "new mail"} {
		t.Run(mode, func(t *testing.T) {
			store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
			started := make(chan struct{})
			release := make(chan struct{})
			compact := make(chan struct{}, 2)
			finish := make(chan struct{})
			calls := 0
			opts := optionsFor(store, func(ctx context.Context, in modelInput) (engine.ModelOutput, error) {
				calls++
				if calls == 1 {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
						return engine.ModelOutput{}, ctx.Err()
					}
					if mode == "running" {
						return output(engine.Message{Kind: engine.AssistantMessage, Phase: "commentary", Payload: json.RawMessage(`"progress"`)}), nil
					}
				} else if mode != "running" && mode != "new mail" {
					t.Error("manual request started an extra chat turn")
				}
				if calls == 2 && mode == "new mail" && in.Messages[len(in.Messages)-1].EventID != "new" {
					t.Error("lost new mail")
				}
				return output(engine.Message{Kind: engine.AssistantMessage, Payload: json.RawMessage(`"done"`)}), nil
			})
			opts.UpdateContext = func(ctx context.Context, in engine.ModelInput, _ *modelcontext.Usage, apply func(string, []history.Seq) error) {
				if !in.ManualCompact {
					return
				}
				engine.SetCompacting(ctx, true)
				compact <- struct{}{}
				select {
				case <-finish:
				case <-ctx.Done():
					return
				}
				if err := apply("manual summary", nil); err != nil {
					t.Error(err)
				}
			}
			eng := newEngine(t, opts)
			createAgent(t, eng, agent)
			if err := eng.RequestCompact(t.Context(), agent); !errors.Is(err, engine.ErrNotFound) {
				t.Fatalf("empty: %v", err)
			}
			post(t, eng, agent, engine.Event{ID: "first", Kind: engine.UserMessage})
			receive(t, started)
			busy := mode == "running" || mode == "wait"
			if !busy {
				close(release)
				awaitState(t, eng, agent, engine.Idle)
			}
			if err := eng.RequestCompact(t.Context(), agent); err != nil {
				t.Fatal(err)
			}
			if busy {
				close(release)
			}
			receive(t, compact)
			if err := eng.RequestCompact(t.Context(), agent); err != nil {
				t.Fatal(err)
			}
			if mode == "new mail" {
				post(t, eng, agent, engine.Event{ID: "new", Kind: engine.UserMessage})
			}
			close(finish)
			awaitState(t, eng, agent, engine.Idle)
			record, err := store.Load(t.Context(), agent)
			if err != nil || record.Checkpoint.ContextSummary != "manual summary" || record.Checkpoint.CompactRequested || record.Checkpoint.CompactOnly || len(compact) > 0 {
				t.Fatalf("manual compact: %+v %v", record.Checkpoint, err)
			}
			want := 1
			if mode == "running" || mode == "new mail" {
				want = 2
			}
			if calls != want {
				t.Fatalf("got %d model turns, want %d", calls, want)
			}
		})
	}
}
