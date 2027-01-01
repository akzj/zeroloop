package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/protocol"
)

type modelInput struct {
	engine.ModelInput
	Messages []engine.Message
}

type modelFunc func(context.Context, modelInput) (engine.ModelOutput, error)

func (f modelFunc) Generate(ctx context.Context, input engine.ModelInput) (engine.ModelOutput, error) {
	entries, err := input.History.ReadAfter(ctx, 0)
	if err != nil {
		return engine.ModelOutput{}, err
	}
	view := modelInput{ModelInput: input}
	for _, entry := range entries {
		view.Messages = append(view.Messages, entry.Message)
	}
	return f(ctx, view)
}

type handlerFunc func(context.Context, engine.AgentRef, engine.Delivery) error

func (f handlerFunc) Handle(ctx context.Context, ref engine.AgentRef, delivery engine.Delivery) error {
	return f(ctx, ref, delivery)
}

var agent = engine.AgentRef{WorkspaceID: "workspace", AgentID: "agent"}

func TestEngineContinuesThroughCommentaryToolsAndPendingMail(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	second := engine.AgentRef{WorkspaceID: "another", AgentID: agent.AgentID}
	calls := make(chan modelInput, 10)
	peerCalls := make(chan modelInput, 1)
	result := engine.Event{ID: "result", Kind: engine.ToolResult, CallID: "search-call"}
	pendingAtFinish := engine.Event{ID: "at-wait", Kind: engine.UserMessage}
	var eng engine.Engine
	deliveries := make(chan engine.Delivery, 5)
	firstCalls := 0

	options := optionsFor(store, func(ctx context.Context, input modelInput) (engine.ModelOutput, error) {
		if input.Agent == second {
			peerCalls <- input
			return finishTurn(), nil
		}
		calls <- input
		firstCalls++
		switch firstCalls {
		case 1:
			return output(engine.Message{Kind: engine.AssistantMessage, Phase: "commentary", Payload: json.RawMessage(`"working"`)}), nil
		case 2:
			return output(engine.Message{Kind: engine.ToolCall, ToolName: "search", CallID: result.CallID}), nil
		case 3:
			if _, err := eng.Post(ctx, agent, pendingAtFinish); err != nil {
				return engine.ModelOutput{}, err
			}
		}
		return finishTurn(), nil
	})
	options.Handler = handlerFunc(func(ctx context.Context, ref engine.AgentRef, d engine.Delivery) error {
		deliveries <- d
		if d.Message.Kind == engine.ToolCall {
			_, err := eng.Post(ctx, ref, result)
			return err
		}
		return nil
	})
	eng = newEngine(t, options)
	createAgent(t, eng, agent)
	createAgent(t, eng, second)
	post(t, eng, agent, engine.Event{ID: "initial", Kind: engine.UserMessage})
	post(t, eng, second, engine.Event{ID: "second", Kind: engine.UserMessage})

	for _, want := range []engine.MessageKind{
		engine.UserMessage, engine.AssistantMessage, engine.ToolResult, engine.UserMessage,
	} {
		input := receive(t, calls)
		messages := input.Messages
		if input.Agent != agent || messages[len(messages)-1].Kind != want {
			t.Fatalf("last message should be %q, input was %+v", want, input)
		}
	}
	if input := receive(t, peerCalls); input.Agent != second {
		t.Fatalf("second workspace did not run its own input: %+v", input)
	}
	for _, kind := range []engine.MessageKind{engine.AssistantMessage, engine.ToolCall} {
		if delivered := receive(t, deliveries); delivered.Message.Kind != kind {
			t.Fatalf("expected %q to be delivered, got %+v", kind, delivered)
		}
	}
	awaitState(t, eng, agent, engine.Idle)
	if seq := post(t, eng, agent, result); seq != 2 {
		t.Fatalf("duplicate result sequence = %d, want 2", seq)
	}
	_, err := eng.Post(ctx, agent, engine.Event{ID: "other-result", Kind: engine.ToolResult, CallID: result.CallID})
	if !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("second final result should conflict: %v", err)
	}
	post(t, eng, agent, engine.Event{ID: "wake", Kind: engine.UserMessage})
	input := receive(t, calls)
	if got := input.Messages[len(input.Messages)-1].EventID; got != "wake" {
		t.Fatalf("wake input = %q", got)
	}
	awaitState(t, eng, agent, engine.Idle)
}

func TestStartupRecoversPendingBeforeNotificationAndKeepsStoppedAgent(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "data.json")
	store := openStore(t, path)
	stopped := engine.AgentRef{WorkspaceID: agent.WorkspaceID, AgentID: "stopped"}
	must(t, store.CreateWorkspace(ctx, agent.WorkspaceID))
	must(t, store.CreateAgent(ctx, agent, engine.Checkpoint{State: engine.Idle}))
	must(t, store.CreateAgent(ctx, stopped, engine.Checkpoint{State: engine.Stopped}))
	event := engine.Event{ID: "saved", Kind: engine.UserMessage, Payload: json.RawMessage(`{"body": "saved"}`)}
	for _, ref := range []engine.AgentRef{agent, stopped} {
		seq, err := store.Append(ctx, ref, event)
		must(t, err)
		if seq != 1 {
			t.Fatalf("first event sequence = %d", seq)
		}
	}

	calls := make(chan modelInput, 3)
	eng := newEngine(t, optionsFor(openStore(t, path), func(_ context.Context, input modelInput) (engine.ModelOutput, error) {
		calls <- input
		return finishTurn(), nil
	}))
	input := receive(t, calls)
	if input.Agent != agent || len(input.Messages) != 1 || input.Messages[0].EventID != event.ID || input.Messages[0].At.IsZero() {
		t.Fatalf("waiting agent did not recover pending input: %+v", input)
	}
	awaitState(t, eng, agent, engine.Idle)
	status, err := eng.Status(ctx, stopped)
	must(t, err)
	if status.State != engine.Stopped {
		t.Fatalf("unexpected state: %+v", status)
	}
	must(t, eng.Resume(ctx, stopped))
	if input := receive(t, calls); input.Agent != stopped || input.Messages[0].EventSeq != 1 {
		t.Fatalf("stopped agent did not recover pending input: %+v", input)
	}
	// Dedupe metadata must survive both consumption and reopening the file.
	awaitState(t, eng, stopped, engine.Idle)
	must(t, eng.Close(ctx))
	seq, err := openStore(t, path).Append(ctx, stopped, event)
	must(t, err)
	if seq != 1 {
		t.Fatalf("reopened store did not deduplicate: %d", seq)
	}
}

func TestPostPersistsRunnableAgentAndRejectsConflictingEvent(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "agents")
	store := openStore(t, path)
	must(t, store.CreateWorkspace(ctx, agent.WorkspaceID))
	must(t, store.CreateAgent(ctx, agent, engine.Checkpoint{State: engine.Idle}))
	_, err := store.Append(ctx, agent, engine.Event{ID: "committed", Kind: engine.UserMessage})
	must(t, err)
	reopened := openStore(t, path)
	ready, err := reopened.ListRunnable(ctx, 4)
	must(t, err)
	if !reflect.DeepEqual(ready, []engine.AgentRef{agent}) {
		t.Fatalf("durable readiness: %v", ready)
	}
	_, err = reopened.Append(ctx, agent, engine.Event{ID: "committed", Kind: engine.UserMessage, Payload: json.RawMessage(`"different"`)})
	if !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("expected conflicting event, got %v", err)
	}
}

func TestCloseKeepsInterruptedRunRecoverable(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "data.json")
	store := openStore(t, path)
	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	options := optionsFor(store, func(ctx context.Context, _ modelInput) (engine.ModelOutput, error) {
		entered <- struct{}{}
		select {
		case <-block:
			return finishTurn(), nil
		case <-ctx.Done():
			return engine.ModelOutput{}, ctx.Err()
		}
	})
	eng, err := engine.New(ctx, options)
	must(t, err)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "first", Kind: engine.UserMessage})
	receive(t, entered)

	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	must(t, eng.Close(closeCtx))
	close(block)

	record, err := openStore(t, path).Load(ctx, agent)
	must(t, err)
	if record.Checkpoint.State != engine.Running {
		t.Fatalf("shutdown checkpoint state = %q, want running", record.Checkpoint.State)
	}
	if len(record.Checkpoint.Deliveries) != 0 {
		t.Fatalf("unexpected deliveries after clean shutdown: %+v", record.Checkpoint.Deliveries)
	}
}

func TestStartupReplaysUnacknowledgedDeliveryWithOriginalID(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "data.json")
	calls := make(chan engine.Delivery, 1)
	options := optionsFor(openStore(t, path), func(context.Context, modelInput) (engine.ModelOutput, error) {
		return output(engine.Message{Kind: engine.ToolCall, ToolName: "lookup", CallID: "original"}), nil
	})
	options.Handler = handlerFunc(func(ctx context.Context, _ engine.AgentRef, delivery engine.Delivery) error {
		calls <- delivery
		<-ctx.Done()
		return ctx.Err()
	})
	eng := newEngine(t, options)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "first", Kind: engine.UserMessage})
	original := receive(t, calls)
	must(t, eng.Close(ctx))

	replayed := make(chan engine.Delivery, 1)
	options = optionsFor(openStore(t, path), func(context.Context, modelInput) (engine.ModelOutput, error) {
		return finishTurn(), nil
	})
	options.Handler = handlerFunc(func(_ context.Context, _ engine.AgentRef, delivery engine.Delivery) error {
		replayed <- delivery
		return nil
	})
	eng = newEngine(t, options)
	if next := receive(t, replayed); next.ID != original.ID || next.Message.CallID != original.Message.CallID {
		t.Fatalf("delivery identity changed on replay: original=%+v replayed=%+v", original, next)
	}
	awaitState(t, eng, agent, engine.Idle)
}

func TestStopAndResumeWaitForPreviousRunToRelease(t *testing.T) {
	testStoppedRun(t, false)
}
func TestArchiveDiscardsLateModelOutput(t *testing.T) {
	testStoppedRun(t, true)
}
func testStoppedRun(t *testing.T, archive bool) {
	ctx := t.Context()
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	release := make(chan struct{})
	deferFunc := sync.OnceFunc(func() { close(release) })
	calls := make(chan modelInput, 3)
	options := optionsFor(store, func(_ context.Context, input modelInput) (engine.ModelOutput, error) {
		calls <- input
		if len(input.Messages) == 1 {
			<-release
			return output(engine.Message{Kind: engine.AssistantMessage}), nil
		}
		return finishTurn(), nil
	})
	eng := newEngine(t, options)
	defer deferFunc()
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "first", Kind: engine.UserMessage})
	receive(t, calls)
	if archive {
		must(t, eng.SetArchived(ctx, agent, true, 1))
		if !errors.Is(eng.Resume(ctx, agent), engine.ErrInvalidState) {
			t.Fatal("resumed archived agent")
		}
		must(t, eng.SetArchived(ctx, agent, false, 2))
		awaitState(t, eng, agent, engine.Stopped)
	} else {
		must(t, eng.Stop(ctx, agent))
	}
	post(t, eng, agent, engine.Event{ID: "stopped", Kind: engine.UserMessage})
	must(t, eng.Resume(ctx, agent))
	status, err := eng.Status(ctx, agent)
	must(t, err)
	if status.State != engine.Idle {
		t.Fatalf("resume should be queued behind old ownership: %+v", status)
	}
	deferFunc()
	if got := messageIDs(receive(t, calls)); !reflect.DeepEqual(got, []string{"first", "stopped"}) {
		t.Fatalf("obsolete run committed or input was lost: %v", got)
	}
	awaitState(t, eng, agent, engine.Idle)
}

type failingStore struct {
	engine.Store
}

func (s *failingStore) Commit(ctx context.Context, ref engine.AgentRef, expected engine.Revision, next engine.Checkpoint, messages []engine.Message) (engine.Revision, error) {
	if next.ConsumedThrough == 1 && next.State == engine.Running {
		return 0, errors.New("injected pre-model checkpoint failure")
	}
	return s.Store.Commit(ctx, ref, expected, next, messages)
}

func TestCheckpointFailurePreventsModelCall(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	calls := make(chan modelInput, 1)
	options := optionsFor(store, func(_ context.Context, input modelInput) (engine.ModelOutput, error) {
		calls <- input
		return finishTurn(), nil
	})
	options.Store = &failingStore{Store: store}
	eng := newEngine(t, options)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "pending", Kind: engine.UserMessage})
	if status := awaitFailure(t, eng, agent); status.State != engine.Idle {
		t.Fatalf("state after failure: %+v", status)
	}
	select {
	case <-calls:
		t.Fatal("model called after checkpoint failure")
	default:
	}
	pending, err := store.ReadAfter(t.Context(), agent, 0)
	must(t, err)
	if len(pending) != 1 || pending[0].ID != "pending" {
		t.Fatalf("pending input was lost: %+v", pending)
	}
}

func TestLegacyWaitCannotBeGenerated(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	dispatched := make(chan engine.Delivery, 1)
	options := optionsFor(store, func(context.Context, modelInput) (engine.ModelOutput, error) {
		return output(
			engine.Message{Kind: protocol.LegacyWait, CallID: "wait-1", ToolName: "wait"},
			engine.Message{Kind: engine.ToolCall, ToolName: "tool", CallID: "one"},
		), nil
	})
	options.Handler = handlerFunc(func(_ context.Context, _ engine.AgentRef, d engine.Delivery) error {
		dispatched <- d
		return nil
	})
	eng := newEngine(t, options)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "first", Kind: engine.UserMessage})
	if status := awaitFailure(t, eng, agent); status.State != engine.Idle {
		t.Fatalf("state after failure: %+v", status)
	}
	select {
	case delivery := <-dispatched:
		t.Fatalf("dispatched invalid turn: %+v", delivery)
	default:
	}
}

func TestToolActivityMatchesSnapshotAndClearsOnStop(t *testing.T) {
	states := make(chan protocol.AgentState, 8)
	options := optionsFor(openStore(t, t.TempDir()), func(context.Context, modelInput) (engine.ModelOutput, error) {
		return output(engine.Message{Kind: engine.ToolCall, ToolName: "tool", CallID: "1"}), nil
	})
	options.OnStateChange = func(c protocol.AgentStateChange) { states <- c.State }
	options.Handler = handlerFunc(func(ctx context.Context, _ engine.AgentRef, _ engine.Delivery) error {
		<-ctx.Done()
		return ctx.Err()
	})
	eng := newEngine(t, options)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "input", Kind: engine.UserMessage})
	for _, want := range []protocol.AgentState{protocol.AgentThinking, protocol.AgentExecuting} {
		if got := receive(t, states); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	st, err := eng.Status(t.Context(), agent)
	must(t, err)
	if st.Activity != protocol.AgentExecuting {
		t.Fatalf("snapshot activity = %s", st.Activity)
	}
	must(t, eng.Stop(t.Context(), agent))
	if got := receive(t, states); got != protocol.AgentStopped {
		t.Fatalf("got %s", got)
	}
	if st := awaitState(t, eng, agent, engine.Stopped); st.Activity != "" {
		t.Fatalf("stale activity = %s", st.Activity)
	}
}

func TestTextAndToolAreDelivered(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	dispatched := make(chan engine.Delivery, 2)
	step := 0
	options := optionsFor(store, func(context.Context, modelInput) (engine.ModelOutput, error) {
		step++
		if step == 1 {
			return output(
				engine.Message{Kind: engine.AssistantMessage, Phase: "commentary", Payload: json.RawMessage(`"working"`)},
				engine.Message{Kind: engine.ToolCall, ToolName: "tool", CallID: "one", Payload: json.RawMessage(`{}`)},
			), nil
		}
		return finishTurn(), nil
	})
	options.Handler = handlerFunc(func(_ context.Context, _ engine.AgentRef, d engine.Delivery) error {
		dispatched <- d
		return nil
	})
	eng := newEngine(t, options)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "first", Kind: engine.UserMessage})
	first := receive(t, dispatched)
	second := receive(t, dispatched)
	if first.Message.Kind != engine.AssistantMessage || second.Message.Kind != engine.ToolCall {
		t.Fatalf("unexpected deliveries: %+v %+v", first, second)
	}
	post(t, eng, agent, engine.Event{ID: "result", Kind: engine.ToolResult, CallID: "one"})
	awaitState(t, eng, agent, engine.Idle)
}

func TestLastExchangePersistsOnSuccessAndFailure(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	calls := make(chan int, 2)
	n := 0
	eng := newEngine(t, optionsFor(store, func(context.Context, modelInput) (engine.ModelOutput, error) {
		n++
		calls <- n
		out := engine.ModelOutput{}
		if n == 1 {
			out.Exchange.Request = json.RawMessage(`{"n":1}`)
			out.Exchange.Response = json.RawMessage(`{"ok":true}`)
			out.Silent = true
			return out, nil
		}
		out.Exchange.Request = json.RawMessage(`{"n":2}`)
		out.Exchange.Response = json.RawMessage(`{"ok":false}`)
		return out, errors.New("provider down")
	}))
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "go", Kind: engine.UserMessage})
	if got := receive(t, calls); got != 1 {
		t.Fatalf("first call = %d", got)
	}
	awaitState(t, eng, agent, engine.Idle)
	exchange, err := store.LastExchange(t.Context(), agent)
	must(t, err)
	assertExchange(t, exchange, `{"n":1}`, `{"ok":true}`)

	post(t, eng, agent, engine.Event{ID: "again", Kind: engine.UserMessage})
	if got := receive(t, calls); got != 2 {
		t.Fatalf("second call = %d", got)
	}
	awaitFailure(t, eng, agent)
	exchange, err = store.LastExchange(t.Context(), agent)
	must(t, err)
	assertExchange(t, exchange, `{"n":2}`, `{"ok":false}`)
}

func assertExchange(t *testing.T, got *engine.ModelExchange, wantRequest, wantResponse string) {
	t.Helper()
	if got == nil {
		t.Fatal("expected last_exchange")
	}
	var request, response, wantReq, wantResp any
	must(t, json.Unmarshal(got.Request, &request))
	must(t, json.Unmarshal(got.Response, &response))
	must(t, json.Unmarshal([]byte(wantRequest), &wantReq))
	must(t, json.Unmarshal([]byte(wantResponse), &wantResp))
	if !reflect.DeepEqual(request, wantReq) || !reflect.DeepEqual(response, wantResp) {
		t.Fatalf("exchange = {request:%s response:%s}", got.Request, got.Response)
	}
}

func optionsFor(store *jsonstore.Store, model modelFunc) engine.Options {
	return engine.Options{
		Model: model, Store: store,
		Handler: handlerFunc(func(context.Context, engine.AgentRef, engine.Delivery) error { return nil }),
	}
}

func openStore(t *testing.T, path string) *jsonstore.Store {
	t.Helper()
	store, err := jsonstore.Open(path)
	must(t, err)
	return store
}

func newEngine(t *testing.T, options engine.Options) engine.Engine {
	t.Helper()
	eng, err := engine.New(t.Context(), options)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		must(t, eng.Close(ctx))
	})
	return eng
}

func createAgent(t *testing.T, eng engine.Engine, ref engine.AgentRef) {
	t.Helper()
	if err := eng.CreateWorkspace(t.Context(), ref.WorkspaceID); !errors.Is(err, engine.ErrExists) {
		must(t, err)
	}
	must(t, eng.CreateAgent(t.Context(), ref))
}

func post(t *testing.T, eng engine.Engine, ref engine.AgentRef, event engine.Event) engine.EventSeq {
	t.Helper()
	seq, err := eng.Post(t.Context(), ref, event)
	must(t, err)
	return seq
}

func awaitState(t *testing.T, eng engine.Engine, ref engine.AgentRef, want engine.State) engine.Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := eng.Status(t.Context(), ref)
		must(t, err)
		if status.State == want {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("state: %+v, want %s", status, want)
		}
		time.Sleep(time.Millisecond)
	}
}

func awaitFailure(t *testing.T, eng engine.Engine, ref engine.AgentRef) engine.Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := eng.Status(t.Context(), ref)
		must(t, err)
		if status.Failure != "" {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected failure in status: %+v", status)
		}
		time.Sleep(time.Millisecond)
	}
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("expected work did not arrive")
		var zero T
		return zero
	}
}

func messageIDs(input modelInput) []string {
	var ids []string
	for _, message := range input.Messages {
		ids = append(ids, message.EventID)
	}
	return ids
}

func output(messages ...engine.Message) engine.ModelOutput {
	return engine.ModelOutput{Messages: messages}
}

func finishTurn() engine.ModelOutput {
	return engine.ModelOutput{Silent: true}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestParkIfIdlePreservesMailDuringDelivery(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	var eng engine.Engine
	calls := make(chan modelInput, 4)
	opts := optionsFor(store, func(_ context.Context, in modelInput) (engine.ModelOutput, error) {
		calls <- in
		out := output(engine.Message{Kind: engine.AssistantMessage, Payload: json.RawMessage(`"answer"`)})

		return out, nil
	})
	opts.Handler = handlerFunc(func(ctx context.Context, ref engine.AgentRef, d engine.Delivery) error {
		if d.SourceEventID == "first" {
			_, err := eng.Post(ctx, ref, engine.Event{ID: "during", Kind: engine.UserMessage})
			return err
		}
		return nil
	})
	eng = newEngine(t, opts)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "first", Kind: engine.UserMessage})
	for _, id := range []string{"first", "during", "after"} {
		if id == "after" {
			awaitState(t, eng, agent, engine.Idle)
			post(t, eng, agent, engine.Event{ID: id, Kind: engine.UserMessage})
		}
		in := receive(t, calls)
		if got := in.Messages[len(in.Messages)-1].EventID; got != id {
			t.Fatalf("event %q, want %q", got, id)
		}
	}
	awaitState(t, eng, agent, engine.Idle)
	if len(calls) != 0 {
		t.Fatal("extra inference after final delivery")
	}
}

func TestDeliveryBatchAcknowledgesOnlySuccessfulSiblings(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	first := true
	opts := optionsFor(store, func(context.Context, modelInput) (engine.ModelOutput, error) {
		if !first {
			return finishTurn(), nil
		}
		first = false
		return output(engine.Message{Kind: engine.ToolCall, ToolName: "read", CallID: "slow"}, engine.Message{Kind: engine.ToolCall, ToolName: "read", CallID: "fast"}, engine.Message{Kind: engine.ToolCall, ToolName: "edit", CallID: "barrier"}), nil
	})
	opts.DeliveryLimit = 2
	opts.DeliveryGroup = func(d engine.Delivery) string {
		if d.Message.ToolName == "read" {
			return "read"
		}
		return ""
	}
	started := make(chan engine.Delivery, 6)
	release := make(chan struct{})
	retry := true
	opts.Handler = handlerFunc(func(ctx context.Context, _ engine.AgentRef, d engine.Delivery) error {
		started <- d
		if d.Message.CallID == "slow" && retry {
			retry = false
			select {
			case <-release:
				return engine.ErrRetryDelivery
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	eng := newEngine(t, opts)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "start", Kind: engine.UserMessage})
	a, b := receive(t, started), receive(t, started)
	if a.Message.CallID == "fast" {
		a, b = b, a
	}
	if a.Message.CallID != "slow" || b.Message.CallID != "fast" {
		t.Fatal(a, b)
	}
	close(release)
	if d := receive(t, started); d.ID != a.ID {
		t.Fatalf("wrong retry %v", d)
	}
	if d := receive(t, started); d.Message.CallID != "barrier" {
		t.Fatalf("unexpected replay %v", d)
	}
}

func TestReplayUsesDurableToolReceipt(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	var eng engine.Engine
	done := make(chan struct{}, 1)
	opts := optionsFor(store, func(ctx context.Context, in modelInput) (engine.ModelOutput, error) {
		if len(in.Messages) == 1 {
			return output(engine.Message{Kind: engine.ToolCall, ToolName: "query", CallID: "query-1"}), nil
		}
		if in.Messages[len(in.Messages)-1].Kind != engine.ToolResult {
			t.Error("missing result")
		}
		done <- struct{}{}
		return finishTurn(), nil
	})
	calls := make(chan string, 2)
	opts.Handler = handlerFunc(func(ctx context.Context, ref engine.AgentRef, d engine.Delivery) error {
		calls <- d.ID
		if _, err := eng.Post(ctx, ref, engine.Event{ID: d.ID + ":result", Kind: engine.ToolResult, CallID: d.Message.CallID}); err != nil {
			return err
		}
		return engine.ErrRetryDelivery
	})
	eng = newEngine(t, opts)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "start", Kind: engine.UserMessage})
	receive(t, done)
	if len(calls) != 1 {
		t.Fatal("replayed a delivered call")
	}
}

func TestControlDeliveryBypassesFullGroups(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	calls := []engine.Message{}
	for _, name := range []string{"run", "run", "read", "read", "cancel"} {
		calls = append(calls, engine.Message{Kind: engine.ToolCall, ToolName: name, CallID: string(rune('a' + len(calls)))})
	}
	first := true
	opts := optionsFor(store, func(context.Context, modelInput) (engine.ModelOutput, error) {
		if !first {
			return finishTurn(), nil
		}
		first = false
		return output(calls...), nil
	})
	opts.DeliveryGroup = func(d engine.Delivery) string { return d.Message.ToolName }
	opts.DeliveryLimit = 1
	started := make(chan string, len(calls))
	release := make(chan struct{})
	opts.Handler = handlerFunc(func(ctx context.Context, _ engine.AgentRef, d engine.Delivery) error {
		started <- d.Message.CallID
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	eng := newEngine(t, opts)
	defer close(release)
	createAgent(t, eng, agent)
	post(t, eng, agent, engine.Event{ID: "start", Kind: engine.UserMessage})
	want := map[string]bool{"a": true, "c": true, "e": true}
	for range 3 {
		id := receive(t, started)
		if !want[id] {
			t.Fatalf("unexpected delivery %q", id)
		}
		delete(want, id)
	}
}
