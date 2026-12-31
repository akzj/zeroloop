package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/workeragent/compact"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

type temporaryModelError struct{}

func (temporaryModelError) Error() string                { return "temporary" }
func (temporaryModelError) FailureCode() string          { return "model_timeout" }
func (temporaryModelError) RecoveryDelay() time.Duration { return 0 }

func TestLongOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		ctx := t.Context()
		start := time.Now()
		var count atomic.Int32
		var mu sync.Mutex
		var notices []string
		options := optionsFor(openStore(t, root), func(_ context.Context, in modelInput) (engine.ModelOutput, error) {
			attempts := count.Add(1)
			if in.RecoveryProbe != (attempts > 1) {
				t.Errorf("incorrect probe on %d", attempts)
			}
			if time.Since(start) < 30*time.Minute {
				return engine.ModelOutput{}, temporaryModelError{}
			}
			if len(in.Messages) != 2 {
				t.Errorf("lost mail: %d", len(in.Messages))
			}
			return finishTurn(), nil
		})
		options.ReportRunFailure = func(_ context.Context, _ engine.AgentRef, _, code string) error {
			mu.Lock()
			defer mu.Unlock()
			notices = append(notices, code)
			return nil
		}
		eng, err := engine.New(ctx, options)
		must(t, err)
		createAgent(t, eng, agent)
		post(t, eng, agent, engine.Event{ID: "goal", Kind: engine.UserMessage})
		synctest.Wait()
		status, err := eng.Status(ctx, agent)
		must(t, err)
		if status.Recovery == nil || count.Load() != 1 {
			t.Fatalf("not scheduled: %+v", status)
		}
		must(t, eng.Close(ctx))
		options.Store = openStore(t, root)
		eng, err = engine.New(ctx, options)
		must(t, err)
		defer eng.Close(ctx)
		post(t, eng, agent, engine.Event{ID: "extra", Kind: engine.UserMessage})
		time.Sleep(59 * time.Second)
		synctest.Wait()
		if count.Load() != 1 {
			t.Fatal("new event bypassed recovery")
		}
		for range 45 {
			time.Sleep(time.Minute)
			synctest.Wait()
			mu.Lock()
			complete := len(notices) == 2
			mu.Unlock()
			if complete {
				break
			}
		}
		status, err = eng.Status(ctx, agent)
		must(t, err)
		mu.Lock()
		defer mu.Unlock()
		attempts := count.Load()
		if attempts != 6 || status.Recovery != nil || status.State != engine.Idle || len(notices) != 2 || notices[0] != "model_recovering" || notices[1] != "model_recovered" {
			t.Fatalf("attempts %d notices %v state %+v", attempts, notices, status)
		}
		t.Logf("simulated outage=30m recovered by %s probes=%d", time.Since(start), attempts-1)
	})
}

func TestPausedIdleAndConcurrentResume(t *testing.T) {
	ctx := t.Context()
	seen := make(chan modelInput, 4)
	eng := newEngine(t, optionsFor(openStore(t, t.TempDir()), func(_ context.Context, in modelInput) (engine.ModelOutput, error) {
		seen <- in
		return finishTurn(), nil
	}))
	createAgent(t, eng, agent)
	must(t, eng.Stop(ctx, agent))
	must(t, eng.Resume(ctx, agent))
	st, err := eng.Status(ctx, agent)
	must(t, err)
	if st.ResumeRequested || st.State != engine.Idle {
		t.Fatalf("idle resume %+v", st)
	}
	must(t, eng.Stop(ctx, agent))
	post(t, eng, agent, engine.Event{ID: "queued", Kind: engine.UserMessage})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := eng.Resume(ctx, agent); err != nil && !errors.Is(err, engine.ErrInvalidState) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(receive(t, seen).Messages) != 1 {
		t.Fatal("unexpected idle inference")
	}
	awaitState(t, eng, agent, engine.Idle)
	if len(seen) > 0 {
		t.Fatal("duplicate inference")
	}
}

type evalSelector struct{}

func (evalSelector) Complete(_ context.Context, _, user string, _ int, accept func(string) error) error {
	var request struct {
		IDs []string `json:"allowed_ids"`
	}
	if err := json.Unmarshal([]byte(user), &request); err != nil {
		return err
	}
	ids := []string{}
	for _, id := range request.IDs {
		if id != "B1" {
			ids = append(ids, id)
		}
	}
	plan, err := json.Marshal(map[string]any{"blocks_to_remove": ids, "summary": "keep goal; read only"})
	if err != nil {
		return err
	}
	return accept(string(plan))
}

func TestThousandTurns(t *testing.T) {
	if os.Getenv("ZEROLOOP_LONG_EVAL") != "1" {
		t.Skip("set ZEROLOOP_LONG_EVAL=1")
	}
	start := time.Now()
	store := openStore(t, t.TempDir())
	done := make(chan struct{})
	calls, compactions, duplicates := 0, 0, 0
	seen := map[string]bool{}
	var eng engine.Engine
	opts := optionsFor(store, func(ctx context.Context, in modelInput) (engine.ModelOutput, error) {
		calls++
		if len(in.Messages) == 0 || in.Messages[0].EventID != "goal" || string(in.Messages[0].Payload) != `"keep goal; read only"` || (calls >= 100 && in.ContextSummary != "keep goal; read only") {
			return engine.ModelOutput{}, fmt.Errorf("lost constraints at %d", calls)
		}
		if calls%100 == 0 && in.Messages[len(in.Messages)-1].Kind != engine.ToolResult {
			return engine.ModelOutput{}, fmt.Errorf("lost new tool result at %d", calls)
		}
		if calls == 1000 {
			close(done)
			return finishTurn(), nil
		}
		result := output(engine.Message{Kind: engine.AssistantMessage, Phase: "commentary", Payload: json.RawMessage(`"progress"`)})
		if calls%100 == 99 {
			result = output(engine.Message{Kind: engine.ToolCall, CallID: fmt.Sprint(calls), ToolName: "fixture"})
		}
		result.Usage = &modelcontext.Usage{TotalTokens: int64(calls)}
		return result, nil
	})
	opts.Handler = handlerFunc(func(_ context.Context, _ engine.AgentRef, d engine.Delivery) error {
		if seen[d.ID] {
			duplicates++
		}
		seen[d.ID] = true
		if d.Message.Kind == engine.ToolCall {
			_, err := eng.Post(t.Context(), agent, engine.Event{ID: "result-" + d.ID, Kind: engine.ToolResult, CallID: d.Message.CallID, Payload: json.RawMessage(`"ok"`)})
			return err
		}
		return nil
	})
	opts.UpdateContext = func(ctx context.Context, in engine.ModelInput, u *modelcontext.Usage, apply func(string, []history.Seq) error) {
		if u.TotalTokens%100 != 99 {
			return
		}
		rows, err := in.History.ReadAfter(ctx, 0)
		if err != nil {
			t.Error(err)
			return
		}
		result, err := compact.Compact(ctx, compact.Input{Entries: rows, LastModelInputThrough: in.LastModelInputThrough, PreviousSummary: in.ContextSummary, Completer: evalSelector{}, RequestIntent: func(context.Context, string, int) (string, error) { return `{"intent":"keep goal; read only"}`, nil }})
		if err != nil {
			t.Error(err)
			return
		}
		for _, seq := range result.Remove {
			if seq >= in.LastModelInputThrough+1 || seq == 1 {
				t.Error("protected entry selected")
			}
		}
		if err := apply(result.Summary, result.Remove); err != nil {
			t.Error(err)
			return
		}
		compactions++
	}
	eng = newEngine(t, opts)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{Kind: engine.UserMessage, ID: "goal", Payload: json.RawMessage(`"keep goal; read only"`)})
	select {
	case <-done:
	case <-time.After(4 * time.Minute):
		t.Fatal("long evaluation timed out")
	}
	awaitState(t, eng, agent, engine.Idle)
	must(t, eng.Close(t.Context()))
	r, err := store.Load(t.Context(), agent)
	must(t, err)
	raw, err := json.Marshal(r.Checkpoint)
	must(t, err)
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	t.Logf("turns=%d compactions=%d deliveries=%d duplicates=%d elapsed=%s checkpoint_bytes=%d heap_bytes=%d", calls, compactions, len(seen), duplicates, time.Since(start), len(raw), mem.HeapAlloc)
	if calls != 1000 || compactions != 10 || duplicates != 0 || len(seen) != 999 {
		t.Fatal("long evaluation failed")
	}
}

func TestRecoveryCapacityAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var active, calls, completed atomic.Int32
		var available atomic.Bool
		opts := optionsFor(openStore(t, t.TempDir()), func(_ context.Context, in modelInput) (engine.ModelOutput, error) {
			if active.Add(1) > 1 {
				t.Error("MaxActive exceeded")
			}
			defer active.Add(-1)
			calls.Add(1)
			if !available.Load() {
				return engine.ModelOutput{}, temporaryModelError{}
			}
			time.Sleep(time.Second)
			completed.Add(1)
			return finishTurn(), nil
		})
		opts.MaxActive = 1
		eng, err := engine.New(ctx, opts)
		must(t, err)
		defer eng.Close(ctx)
		refs := []engine.AgentRef{agent, agent, agent, agent}
		for i := range refs {
			refs[i].AgentID = engine.AgentID(fmt.Sprintf("agent%d", i))
			createAgent(t, eng, refs[i])
			post(t, eng, refs[i], engine.Event{Kind: engine.UserMessage, ID: "goal"})
		}
		synctest.Wait()
		if calls.Load() != 4 {
			t.Fatalf("recovery held capacity: %d", calls.Load())
		}
		must(t, eng.Stop(ctx, refs[0]))
		available.Store(true)
		must(t, eng.Resume(ctx, refs[1]))
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if completed.Load() != 1 {
			t.Fatal("manual resume did not probe early")
		}
		time.Sleep(90 * time.Second)
		synctest.Wait()
		if completed.Load() != 3 {
			t.Fatalf("automatic recovery count=%d", completed.Load())
		}
		st, err := eng.Status(ctx, refs[0])
		must(t, err)
		if st.State != engine.Stopped || st.Recovery != nil {
			t.Fatal("stop lost")
		}
	})
}

func TestToolDeliveryLostAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls, attempts atomic.Int32
		effects := sync.Map{}
		opts := optionsFor(openStore(t, t.TempDir()), func(context.Context, modelInput) (engine.ModelOutput, error) {
			if calls.Add(1) > 1 {
				return finishTurn(), nil
			}
			return output(engine.Message{Kind: engine.ToolCall, ToolName: "fixture", CallID: "job"}), nil
		})
		opts.Handler = handlerFunc(func(_ context.Context, _ engine.AgentRef, d engine.Delivery) error {
			attempts.Add(1)
			if _, seen := effects.LoadOrStore(d.ID, true); !seen {
				return engine.ErrRetryDelivery
			}
			return nil
		})
		eng, err := engine.New(t.Context(), opts)
		must(t, err)
		defer eng.Close(t.Context())
		createAgent(t, eng, agent)
		post(t, eng, agent, engine.Event{ID: "start", Kind: engine.UserMessage})
		synctest.Wait()
		retry, err := eng.Status(t.Context(), agent)
		must(t, err)
		if retry.Activity != protocol.AgentIdle || retry.Deliveries != 1 {
			t.Fatalf("deferred delivery: %+v", retry)
		}
		time.Sleep(4 * time.Second)
		synctest.Wait()
		st, err := eng.Status(t.Context(), agent)
		must(t, err)
		if st.State != engine.Idle || st.Failure != "" || st.Deliveries != 0 || calls.Load() != 2 || attempts.Load() != 2 {
			t.Fatalf("state=%+v calls=%d deliveries=%d", st, calls.Load(), attempts.Load())
		}
	})
}

func TestBudgetRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, dir := t.Context(), t.TempDir()
		var starts []time.Time
		var startsMu sync.Mutex
		opts := optionsFor(openStore(t, dir), func(ctx context.Context, in modelInput) (engine.ModelOutput, error) {
			startsMu.Lock()
			defer startsMu.Unlock()
			starts = append(starts, engine.RunStarted(ctx))
			switch len(starts) {
			case 1:
				engine.PauseBudget(ctx, "agent_daily", time.Now().Add(3*time.Second))
			case 2:
				engine.PauseBudget(ctx, "run_tokens", time.Time{})
			default:
				return finishTurn(), nil
			}
			return engine.ModelOutput{}, errors.New("provider wrapper")
		})
		e, err := engine.New(ctx, opts)
		must(t, err)
		createAgent(t, e, agent)
		post(t, e, agent, engine.Event{ID: "goal", Kind: engine.UserMessage})
		synctest.Wait()
		must(t, e.Close(ctx))
		opts.Store = openStore(t, dir)
		e, err = engine.New(ctx, opts)
		must(t, err)
		defer e.Close(ctx)
		check := func(reason string, n int) {
			synctest.Wait()
			s, err := e.Status(ctx, agent)
			must(t, err)
			startsMu.Lock()
			defer startsMu.Unlock()
			if s.StopReason != reason || len(starts) != n || s.Failure != "" {
				t.Fatalf("starts=%v status=%+v", starts, s)
			}
		}
		check("agent_daily", 1)
		time.Sleep(4 * time.Second)
		check("run_tokens", 2)
		time.Sleep(2 * time.Second)
		check("run_tokens", 2)
		must(t, e.Resume(ctx, agent))
		check("", 3)
		startsMu.Lock()
		defer startsMu.Unlock()
		if starts[0].IsZero() || !starts[0].Equal(starts[1]) || !starts[2].After(starts[1]) {
			t.Fatal(starts)
		}
	})
}

func TestBudgetWorkspaceConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var active, completed atomic.Int32
		opts := optionsFor(openStore(t, t.TempDir()), func(ctx context.Context, in modelInput) (engine.ModelOutput, error) {
			if active.Add(1) > 1 {
				t.Error("workspace cap exceeded")
			}
			defer active.Add(-1)
			time.Sleep(time.Second)
			completed.Add(1)
			return finishTurn(), nil
		})
		opts.MaxActive = 3
		opts.WorkspaceLimit = func(context.Context, engine.AgentRef) (int, error) { return 1, nil }
		e, err := engine.New(t.Context(), opts)
		must(t, err)
		defer e.Close(t.Context())
		for _, id := range []engine.AgentID{"a", "b"} {
			ref := agent
			ref.AgentID = id
			createAgent(t, e, ref)
			post(t, e, ref, engine.Event{ID: "goal", Kind: engine.UserMessage})
		}
		synctest.Wait()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if completed.Load() != 2 {
			t.Fatal(completed.Load())
		}
	})
}

func TestCompactCooldownSurvivesRestart(t *testing.T) {
	for _, mode := range []string{"timer", "resume", "stop"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				root := t.TempDir()
				var calls, updates atomic.Int32
				opts := optionsFor(openStore(t, root), func(_ context.Context, in modelInput) (engine.ModelOutput, error) {
					calls.Add(1)
					if calls.Load() == 1 {
						out := output(engine.Message{Kind: engine.AssistantMessage, Phase: "commentary", Payload: json.RawMessage(`"progress"`)})
						out.Usage = &modelcontext.Usage{TotalTokens: 200000}
						return out, nil
					}
					if updates.Load() != 2 || in.RecoveryProbe {
						t.Error("inference before context update")
					}
					return finishTurn(), nil
				})
				opts.UpdateContext = func(ctx context.Context, in engine.ModelInput, u *modelcontext.Usage, apply func(string, []history.Seq) error) {
					updates.Add(1)
					if updates.Load() == 1 {
						engine.DeferCompaction(ctx, time.Now().Add(5*time.Minute))
					}
				}
				eng, err := engine.New(ctx, opts)
				must(t, err)
				createAgent(t, eng, agent)
				post(t, eng, agent, engine.Event{ID: "start", Kind: engine.UserMessage})
				synctest.Wait()
				st, err := eng.Status(ctx, agent)
				must(t, err)
				if st.CompactRetryAt.IsZero() || st.State != engine.Idle || st.Recovery != nil || calls.Load() != 1 {
					t.Fatalf("unexpected status %+v", st)
				}
				must(t, eng.Close(ctx))
				opts.Store = openStore(t, root)
				eng, err = engine.New(ctx, opts)
				must(t, err)
				defer eng.Close(ctx)
				post(t, eng, agent, engine.Event{ID: "more", Kind: engine.UserMessage})
				time.Sleep(time.Minute)
				synctest.Wait()
				if calls.Load() != 1 || updates.Load() != 1 {
					t.Fatal("cooldown bypassed")
				}
				switch mode {
				case "timer":
					time.Sleep(5 * time.Minute)
				case "resume":
					must(t, eng.Resume(ctx, agent))
				case "stop":
					must(t, eng.Stop(ctx, agent))
					time.Sleep(6 * time.Minute)
					synctest.Wait()
					if calls.Load() != 1 || updates.Load() != 1 {
						t.Fatal("stop bypassed")
					}
					must(t, eng.Resume(ctx, agent))
				}
				synctest.Wait()
				if calls.Load() != 2 || updates.Load() != 2 {
					t.Fatalf("calls=%d updates=%d", calls.Load(), updates.Load())
				}
			})
		})
	}
}
