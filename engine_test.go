package zeroloop_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/wakequeue"
)

type modelInput struct {
	zeroloop.ModelInput
	Messages []zeroloop.Message
}

type modelFunc func(context.Context, modelInput) (zeroloop.ModelOutput, error)

func (f modelFunc) Generate(ctx context.Context, input zeroloop.ModelInput) (zeroloop.ModelOutput, error) {
	entries, err := input.History.ReadAfter(ctx, 0)
	if err != nil {
		return zeroloop.ModelOutput{}, err
	}
	view := modelInput{ModelInput: input}
	for _, entry := range entries {
		view.Messages = append(view.Messages, entry.Message)
	}
	return f(ctx, view)
}

type handlerFunc func(context.Context, zeroloop.AgentRef, zeroloop.Delivery) error

func (f handlerFunc) Handle(ctx context.Context, ref zeroloop.AgentRef, delivery zeroloop.Delivery) error {
	return f(ctx, ref, delivery)
}

var agent = zeroloop.AgentRef{WorkspaceID: "workspace", AgentID: "agent"}

func TestEngineContinuesUntilWaitAndDeliversToolResults(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	second := zeroloop.AgentRef{WorkspaceID: "another", AgentID: agent.AgentID}
	calls := make(chan modelInput, 10)
	peerCalls := make(chan modelInput, 1)
	result := zeroloop.Event{ID: "result", Kind: zeroloop.ToolResult, CallID: "search-call"}
	pendingAtWait := zeroloop.Event{ID: "at-wait", Kind: zeroloop.UserMessage}
	var engine zeroloop.Engine
	deliveries := make(chan zeroloop.Delivery, 5)
	firstCalls := 0

	options := optionsFor(store, func(ctx context.Context, input modelInput) (zeroloop.ModelOutput, error) {
		if input.Agent == second {
			peerCalls <- input
			return wait(), nil
		}
		calls <- input
		firstCalls++
		switch firstCalls {
		case 1:
			return output(zeroloop.Message{Kind: zeroloop.AssistantMessage, Payload: json.RawMessage(`"working"`)}), nil
		case 2:
			return output(zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: "search", CallID: result.CallID}), nil
		case 3:
			if _, err := engine.Post(ctx, agent, pendingAtWait); err != nil {
				return zeroloop.ModelOutput{}, err
			}
		}
		return wait(), nil
	})
	options.Handler = handlerFunc(func(ctx context.Context, ref zeroloop.AgentRef, d zeroloop.Delivery) error {
		deliveries <- d
		if d.Message.Kind == zeroloop.ToolCall {
			_, err := engine.Post(ctx, ref, result)
			return err
		}
		return nil
	})
	engine = newEngine(t, options)
	createAgent(t, engine, agent)
	createAgent(t, engine, second)
	post(t, engine, agent, zeroloop.Event{ID: "initial", Kind: zeroloop.UserMessage})
	post(t, engine, second, zeroloop.Event{ID: "second", Kind: zeroloop.UserMessage})

	for _, want := range []zeroloop.MessageKind{
		zeroloop.UserMessage, zeroloop.AssistantMessage, zeroloop.ToolResult, zeroloop.UserMessage,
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
	for _, kind := range []zeroloop.MessageKind{zeroloop.AssistantMessage, zeroloop.ToolCall} {
		if delivered := receive(t, deliveries); delivered.Message.Kind != kind {
			t.Fatalf("expected %q to be delivered, got %+v", kind, delivered)
		}
	}
	awaitState(t, engine, agent, zeroloop.Waiting)
	if seq := post(t, engine, agent, result); seq != 2 {
		t.Fatalf("duplicate result sequence = %d, want 2", seq)
	}
	_, err := engine.Post(ctx, agent, zeroloop.Event{ID: "other-result", Kind: zeroloop.ToolResult, CallID: result.CallID})
	if !errors.Is(err, zeroloop.ErrConflict) {
		t.Fatalf("second final result should conflict: %v", err)
	}
	post(t, engine, agent, zeroloop.Event{ID: "wake", Kind: zeroloop.UserMessage})
	input := receive(t, calls)
	if got := input.Messages[len(input.Messages)-1].EventID; got != "wake" {
		t.Fatalf("wake input = %q", got)
	}
	awaitState(t, engine, agent, zeroloop.Waiting)
}

func TestStartupRecoversPendingBeforeNotificationAndKeepsStoppedAgent(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "data.json")
	store := openStore(t, path)
	stopped := zeroloop.AgentRef{WorkspaceID: agent.WorkspaceID, AgentID: "stopped"}
	must(t, store.CreateWorkspace(ctx, agent.WorkspaceID))
	must(t, store.CreateAgent(ctx, agent, zeroloop.Checkpoint{State: zeroloop.Waiting}))
	must(t, store.CreateAgent(ctx, stopped, zeroloop.Checkpoint{State: zeroloop.Stopped}))
	event := zeroloop.Event{ID: "saved", Kind: zeroloop.UserMessage, Payload: json.RawMessage(`{"body": "saved"}`)}
	for _, ref := range []zeroloop.AgentRef{agent, stopped} {
		seq, err := store.Append(ctx, ref, event)
		must(t, err)
		if seq != 1 {
			t.Fatalf("first event sequence = %d", seq)
		}
	}

	calls := make(chan modelInput, 3)
	engine := newEngine(t, optionsFor(openStore(t, path), func(_ context.Context, input modelInput) (zeroloop.ModelOutput, error) {
		calls <- input
		return wait(), nil
	}))
	input := receive(t, calls)
	if input.Agent != agent || len(input.Messages) != 1 || input.Messages[0].EventID != event.ID || input.Messages[0].At.IsZero() {
		t.Fatalf("waiting agent did not recover pending input: %+v", input)
	}
	awaitState(t, engine, agent, zeroloop.Waiting)
	status, err := engine.Status(ctx, stopped)
	must(t, err)
	if status.State != zeroloop.Stopped {
		t.Fatalf("unexpected state: %+v", status)
	}
	must(t, engine.Resume(ctx, stopped))
	if input := receive(t, calls); input.Agent != stopped || input.Messages[0].EventSeq != 1 {
		t.Fatalf("stopped agent did not recover pending input: %+v", input)
	}
	// Dedupe metadata must survive both consumption and reopening the file.
	awaitState(t, engine, stopped, zeroloop.Waiting)
	must(t, engine.Close(ctx))
	seq, err := openStore(t, path).Append(ctx, stopped, event)
	must(t, err)
	if seq != 1 {
		t.Fatalf("reopened store did not deduplicate: %d", seq)
	}
}

type observedWakeups struct {
	zeroloop.Wakeups
	notify func(zeroloop.AgentRef)
}

func (w observedWakeups) Notify(ref zeroloop.AgentRef) {
	w.notify(ref)
	w.Wakeups.Notify(ref)
}

func TestPostNotifiesOnlyAfterWritingToJSON(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "data.json")
	store := openStore(t, path)
	notifications := make(chan error, 2)
	options := optionsFor(store, func(context.Context, modelInput) (zeroloop.ModelOutput, error) {
		return wait(), nil
	})
	options.Wakeups = observedWakeups{Wakeups: options.Wakeups, notify: func(ref zeroloop.AgentRef) {
		reopened, err := jsonstore.Open(path)
		if err == nil {
			var pending []zeroloop.QueuedEvent
			pending, err = reopened.ReadAfter(ctx, ref, 0)
			if err == nil && (len(pending) != 1 || pending[0].ID != "committed") {
				err = errors.New("notification preceded the pending message")
			}
		}
		notifications <- err
	}}
	engine := newEngine(t, options)
	createAgent(t, engine, agent)
	must(t, engine.Stop(ctx, agent))
	post(t, engine, agent, zeroloop.Event{ID: "committed", Kind: zeroloop.UserMessage})
	must(t, receive(t, notifications))
	_, err := engine.Post(ctx, agent, zeroloop.Event{
		ID: "committed", Kind: zeroloop.UserMessage, Payload: json.RawMessage(`"different"`),
	})
	if !errors.Is(err, zeroloop.ErrConflict) {
		t.Fatalf("expected conflicting event, got %v", err)
	}
	select {
	case <-notifications:
		t.Fatal("failed append triggered a notification")
	default:
	}
}

func TestCloseParksCleanRunningCheckpoint(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "data.json")
	store := openStore(t, path)
	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	options := optionsFor(store, func(ctx context.Context, _ modelInput) (zeroloop.ModelOutput, error) {
		entered <- struct{}{}
		select {
		case <-block:
			return wait(), nil
		case <-ctx.Done():
			return zeroloop.ModelOutput{}, ctx.Err()
		}
	})
	engine, err := zeroloop.New(ctx, options)
	must(t, err)
	createAgent(t, engine, agent)
	post(t, engine, agent, zeroloop.Event{ID: "first", Kind: zeroloop.UserMessage})
	receive(t, entered)

	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	must(t, engine.Close(closeCtx))
	close(block)

	record, err := openStore(t, path).Load(ctx, agent)
	must(t, err)
	if record.Checkpoint.State != zeroloop.Waiting {
		t.Fatalf("shutdown checkpoint state = %q, want waiting", record.Checkpoint.State)
	}
	if len(record.Checkpoint.Deliveries) != 0 {
		t.Fatalf("unexpected deliveries after clean shutdown: %+v", record.Checkpoint.Deliveries)
	}
}

func TestStartupReplaysUnacknowledgedDeliveryWithOriginalID(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "data.json")
	calls := make(chan zeroloop.Delivery, 1)
	options := optionsFor(openStore(t, path), func(context.Context, modelInput) (zeroloop.ModelOutput, error) {
		return output(zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: "lookup", CallID: "original"}), nil
	})
	options.Handler = handlerFunc(func(ctx context.Context, _ zeroloop.AgentRef, delivery zeroloop.Delivery) error {
		calls <- delivery
		<-ctx.Done()
		return ctx.Err()
	})
	engine := newEngine(t, options)
	createAgent(t, engine, agent)
	post(t, engine, agent, zeroloop.Event{ID: "first", Kind: zeroloop.UserMessage})
	original := receive(t, calls)
	must(t, engine.Close(ctx))

	replayed := make(chan zeroloop.Delivery, 1)
	options = optionsFor(openStore(t, path), func(context.Context, modelInput) (zeroloop.ModelOutput, error) {
		return wait(), nil
	})
	options.Handler = handlerFunc(func(_ context.Context, _ zeroloop.AgentRef, delivery zeroloop.Delivery) error {
		replayed <- delivery
		return nil
	})
	engine = newEngine(t, options)
	if next := receive(t, replayed); next.ID != original.ID || next.Message.CallID != original.Message.CallID {
		t.Fatalf("delivery identity changed on replay: original=%+v replayed=%+v", original, next)
	}
	awaitState(t, engine, agent, zeroloop.Waiting)
}

func TestStopAndResumeWaitForPreviousRunToRelease(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	release := make(chan struct{})
	deferFunc := sync.OnceFunc(func() { close(release) })
	calls := make(chan modelInput, 3)
	options := optionsFor(store, func(_ context.Context, input modelInput) (zeroloop.ModelOutput, error) {
		calls <- input
		if len(input.Messages) == 1 {
			<-release
			return output(zeroloop.Message{Kind: zeroloop.AssistantMessage}), nil
		}
		return wait(), nil
	})
	engine := newEngine(t, options)
	defer deferFunc()
	createAgent(t, engine, agent)
	post(t, engine, agent, zeroloop.Event{ID: "first", Kind: zeroloop.UserMessage})
	receive(t, calls)
	must(t, engine.Stop(ctx, agent))
	post(t, engine, agent, zeroloop.Event{ID: "stopped", Kind: zeroloop.UserMessage})
	must(t, engine.Resume(ctx, agent))
	status, err := engine.Status(ctx, agent)
	must(t, err)
	if status.State != zeroloop.Waiting {
		t.Fatalf("resume should be queued behind old ownership: %+v", status)
	}
	deferFunc()
	if got := messageIDs(receive(t, calls)); !reflect.DeepEqual(got, []string{"first", "stopped"}) {
		t.Fatalf("obsolete run committed or input was lost: %v", got)
	}
	awaitState(t, engine, agent, zeroloop.Waiting)
}

type failingStore struct {
	zeroloop.Store
}

func (s *failingStore) Commit(ctx context.Context, ref zeroloop.AgentRef, expected zeroloop.Revision, next zeroloop.Checkpoint, messages []zeroloop.Message) (zeroloop.Revision, error) {
	if next.ConsumedThrough == 1 && next.State == zeroloop.Running {
		return 0, errors.New("injected pre-model checkpoint failure")
	}
	return s.Store.Commit(ctx, ref, expected, next, messages)
}

func TestCheckpointFailurePreventsModelCall(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	calls := make(chan modelInput, 1)
	options := optionsFor(store, func(_ context.Context, input modelInput) (zeroloop.ModelOutput, error) {
		calls <- input
		return wait(), nil
	})
	options.Store = &failingStore{Store: store}
	engine := newEngine(t, options)
	createAgent(t, engine, agent)
	post(t, engine, agent, zeroloop.Event{ID: "pending", Kind: zeroloop.UserMessage})
	if status := awaitFailure(t, engine, agent); status.State != zeroloop.Waiting {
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

func TestWaitBeforeToolDoesNotDispatch(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	dispatched := make(chan zeroloop.Delivery, 1)
	options := optionsFor(store, func(context.Context, modelInput) (zeroloop.ModelOutput, error) {
		return output(
			zeroloop.Message{Kind: zeroloop.Wait, CallID: "wait-1", ToolName: "wait"},
			zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: "tool", CallID: "one"},
		), nil
	})
	options.Handler = handlerFunc(func(_ context.Context, _ zeroloop.AgentRef, d zeroloop.Delivery) error {
		dispatched <- d
		return nil
	})
	engine := newEngine(t, options)
	createAgent(t, engine, agent)
	post(t, engine, agent, zeroloop.Event{ID: "first", Kind: zeroloop.UserMessage})
	if status := awaitFailure(t, engine, agent); status.State != zeroloop.Waiting {
		t.Fatalf("state after failure: %+v", status)
	}
	select {
	case delivery := <-dispatched:
		t.Fatalf("dispatched invalid turn: %+v", delivery)
	default:
	}
}

func TestTextAndToolThenWaitAreDelivered(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	dispatched := make(chan zeroloop.Delivery, 2)
	step := 0
	options := optionsFor(store, func(context.Context, modelInput) (zeroloop.ModelOutput, error) {
		step++
		if step == 1 {
			return output(
				zeroloop.Message{Kind: zeroloop.AssistantMessage, Payload: json.RawMessage(`"working"`)},
				zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: "tool", CallID: "one", Payload: json.RawMessage(`{}`)},
				zeroloop.Message{Kind: zeroloop.Wait, CallID: "wait-1", ToolName: "wait"},
			), nil
		}
		return wait(), nil
	})
	options.Handler = handlerFunc(func(_ context.Context, _ zeroloop.AgentRef, d zeroloop.Delivery) error {
		dispatched <- d
		return nil
	})
	engine := newEngine(t, options)
	createAgent(t, engine, agent)
	post(t, engine, agent, zeroloop.Event{ID: "first", Kind: zeroloop.UserMessage})
	first := receive(t, dispatched)
	second := receive(t, dispatched)
	if first.Message.Kind != zeroloop.AssistantMessage || second.Message.Kind != zeroloop.ToolCall {
		t.Fatalf("unexpected deliveries: %+v %+v", first, second)
	}
	post(t, engine, agent, zeroloop.Event{ID: "result", Kind: zeroloop.ToolResult, CallID: "one"})
	awaitState(t, engine, agent, zeroloop.Waiting)
}

func TestLastExchangePersistsOnSuccessAndFailure(t *testing.T) {
	store := openStore(t, filepath.Join(t.TempDir(), "data.json"))
	calls := make(chan int, 2)
	n := 0
	engine := newEngine(t, optionsFor(store, func(context.Context, modelInput) (zeroloop.ModelOutput, error) {
		n++
		calls <- n
		out := zeroloop.ModelOutput{}
		if n == 1 {
			out.Exchange.Request = json.RawMessage(`{"n":1}`)
			out.Exchange.Response = json.RawMessage(`{"ok":true}`)
			out.Messages = wait().Messages
			return out, nil
		}
		out.Exchange.Request = json.RawMessage(`{"n":2}`)
		out.Exchange.Response = json.RawMessage(`{"ok":false}`)
		return out, errors.New("provider down")
	}))
	createAgent(t, engine, agent)
	post(t, engine, agent, zeroloop.Event{ID: "go", Kind: zeroloop.UserMessage})
	if got := receive(t, calls); got != 1 {
		t.Fatalf("first call = %d", got)
	}
	awaitState(t, engine, agent, zeroloop.Waiting)
	record, err := store.Load(t.Context(), agent)
	must(t, err)
	assertExchange(t, record.Checkpoint.LastExchange, `{"n":1}`, `{"ok":true}`)

	post(t, engine, agent, zeroloop.Event{ID: "again", Kind: zeroloop.UserMessage})
	if got := receive(t, calls); got != 2 {
		t.Fatalf("second call = %d", got)
	}
	awaitFailure(t, engine, agent)
	record, err = store.Load(t.Context(), agent)
	must(t, err)
	assertExchange(t, record.Checkpoint.LastExchange, `{"n":2}`, `{"ok":false}`)
}

func assertExchange(t *testing.T, got *zeroloop.ModelExchange, wantRequest, wantResponse string) {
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

func optionsFor(store *jsonstore.Store, model modelFunc) zeroloop.Options {
	return zeroloop.Options{
		Model: model, Store: store, Mailbox: store, Wakeups: wakequeue.New(),
		Handler: handlerFunc(func(context.Context, zeroloop.AgentRef, zeroloop.Delivery) error { return nil }),
	}
}

func openStore(t *testing.T, path string) *jsonstore.Store {
	t.Helper()
	store, err := jsonstore.Open(path)
	must(t, err)
	return store
}

func newEngine(t *testing.T, options zeroloop.Options) zeroloop.Engine {
	t.Helper()
	engine, err := zeroloop.New(t.Context(), options)
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		must(t, engine.Close(ctx))
	})
	return engine
}

func createAgent(t *testing.T, engine zeroloop.Engine, ref zeroloop.AgentRef) {
	t.Helper()
	if err := engine.CreateWorkspace(t.Context(), ref.WorkspaceID); !errors.Is(err, zeroloop.ErrExists) {
		must(t, err)
	}
	must(t, engine.CreateAgent(t.Context(), ref))
}

func post(t *testing.T, engine zeroloop.Engine, ref zeroloop.AgentRef, event zeroloop.Event) zeroloop.EventSeq {
	t.Helper()
	seq, err := engine.Post(t.Context(), ref, event)
	must(t, err)
	return seq
}

func awaitState(t *testing.T, engine zeroloop.Engine, ref zeroloop.AgentRef, want zeroloop.State) zeroloop.Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := engine.Status(t.Context(), ref)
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

func awaitFailure(t *testing.T, engine zeroloop.Engine, ref zeroloop.AgentRef) zeroloop.Status {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, err := engine.Status(t.Context(), ref)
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

func output(messages ...zeroloop.Message) zeroloop.ModelOutput {
	return zeroloop.ModelOutput{Messages: messages}
}

func wait() zeroloop.ModelOutput {
	return output(zeroloop.Message{Kind: zeroloop.Wait})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
