package zeroloop

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

type engine struct {
	options Options
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	work    sync.WaitGroup

	mu     sync.Mutex
	closed bool
	agents map[AgentRef]*agent
}

type agent struct {
	mu            sync.Mutex
	cancel        context.CancelFunc
	wakeOnRelease bool
	failure       string
}

// New restores agent state and starts the configured number of shared workers.
// The supplied context controls initialization. Use Close to end the engine.
func New(ctx context.Context, options Options) (Engine, error) {
	if options.Workers < 1 || options.Model == nil || options.Handler == nil ||
		options.Store == nil || options.Mailbox == nil || options.Wakeups == nil {
		return nil, fmt.Errorf("%w: workers, model, handler, store, mailbox and wakeups are required", ErrInvalid)
	}
	e := &engine{options: options, agents: make(map[AgentRef]*agent), done: make(chan struct{})}
	ready, err := e.restore(ctx)
	if err != nil {
		return nil, fmt.Errorf("restore agents: %w", err)
	}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	e.work.Add(options.Workers)
	for range options.Workers {
		go e.worker()
	}
	for _, ref := range ready {
		options.Wakeups.Notify(ref)
	}
	return e, nil
}

func (e *engine) restore(ctx context.Context) ([]AgentRef, error) {
	refs, err := e.options.Store.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	var ready []AgentRef
	for _, ref := range refs {
		e.agents[ref] = &agent{}
		record, err := e.options.Store.Load(ctx, ref)
		if err != nil {
			return nil, err
		}
		pending, err := e.runnable(ctx, ref, record.Checkpoint)
		if err != nil {
			return nil, err
		}
		if pending {
			ready = append(ready, ref)
		}
	}
	return ready, nil
}

func (e *engine) runnable(ctx context.Context, ref AgentRef, checkpoint Checkpoint) (bool, error) {
	switch checkpoint.State {
	case Running:
		return true, nil
	case Waiting:
		if checkpoint.ResumeRequested {
			return true, nil
		}
		events, err := e.options.Mailbox.ReadAfter(ctx, ref, checkpoint.ConsumedThrough)
		return len(events) != 0, err
	case Stopped:
		return false, nil
	default:
		return false, fmt.Errorf("%w: agent %v has state %q", ErrInvalidState, ref, checkpoint.State)
	}
}

func (e *engine) CreateWorkspace(ctx context.Context, id WorkspaceID) error {
	if err := e.begin(); err != nil {
		return err
	}
	defer e.work.Done()
	if id == "" {
		return fmt.Errorf("%w: workspace ID is required", ErrInvalid)
	}
	return e.options.Store.CreateWorkspace(ctx, id)
}

func (e *engine) CreateAgent(ctx context.Context, ref AgentRef) error {
	if err := e.begin(); err != nil {
		return err
	}
	defer e.work.Done()
	if ref.WorkspaceID == "" || ref.AgentID == "" {
		return fmt.Errorf("%w: workspace and agent IDs are required", ErrInvalid)
	}
	if err := e.options.Store.CreateAgent(ctx, ref, Checkpoint{State: Waiting}); err != nil {
		return err
	}
	e.mu.Lock()
	e.agents[ref] = &agent{}
	e.mu.Unlock()
	return nil
}

func (e *engine) Post(ctx context.Context, ref AgentRef, event Event) (EventSeq, error) {
	if err := e.begin(); err != nil {
		return 0, err
	}
	defer e.work.Done()
	if err := validateEvent(event); err != nil {
		return 0, err
	}
	a, err := e.lookup(ref)
	if err != nil {
		return 0, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if event.Kind == ToolResult {
		if err := e.checkToolResult(ctx, ref, event); err != nil {
			return 0, err
		}
	}
	seq, err := e.options.Mailbox.Append(ctx, ref, event)
	if err != nil {
		return 0, err
	}
	e.options.Wakeups.Notify(ref)
	return seq, nil
}

func validateEvent(event Event) error {
	if event.ID == "" || !validPayload(event.Payload) {
		return fmt.Errorf("%w: event needs an ID and any payload must be valid JSON", ErrInvalid)
	}
	switch event.Kind {
	case UserMessage, ExternalEvent:
		return nil
	case ToolResult:
		if event.CallID != "" {
			return nil
		}
	}
	return fmt.Errorf("%w: invalid event kind or missing call ID for %q", ErrInvalid, event.Kind)
}

func validPayload(payload json.RawMessage) bool {
	return len(payload) == 0 || json.Valid(payload)
}

func (e *engine) checkToolResult(ctx context.Context, ref AgentRef, event Event) error {
	record, err := e.options.Store.Load(ctx, ref)
	if err != nil {
		return err
	}
	resultID, exists := record.Checkpoint.ToolCalls[event.CallID]
	if !exists {
		return fmt.Errorf("%w: tool call %q", ErrNotFound, event.CallID)
	}
	if resultID != "" {
		if resultID == event.ID {
			return nil
		}
		return fmt.Errorf("%w: tool call %q already has a result", ErrConflict, event.CallID)
	}
	pending, err := e.options.Mailbox.ReadAfter(ctx, ref, record.Checkpoint.ConsumedThrough)
	if err != nil {
		return err
	}
	for _, queued := range pending {
		if queued.Kind == ToolResult && queued.CallID == event.CallID && queued.ID != event.ID {
			return fmt.Errorf("%w: tool call %q already has a result", ErrConflict, event.CallID)
		}
	}
	return nil
}

func (e *engine) Status(ctx context.Context, ref AgentRef) (Status, error) {
	if err := e.begin(); err != nil {
		return Status{}, err
	}
	defer e.work.Done()
	a, err := e.lookup(ref)
	if err != nil {
		return Status{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	record, err := e.options.Store.Load(ctx, ref)
	if a.failure != "" {
		return Status{State: Stopped, Revision: record.Revision, Failure: a.failure}, nil
	}
	if err != nil {
		return Status{}, err
	}
	checkpoint := record.Checkpoint
	pending, err := e.options.Mailbox.ReadAfter(ctx, ref, checkpoint.ConsumedThrough)
	if err != nil {
		return Status{}, err
	}
	return Status{
		State: checkpoint.State, Revision: record.Revision, Pending: len(pending),
		ResumeRequested: checkpoint.ResumeRequested, Failure: checkpoint.Failure,
	}, nil
}

func (e *engine) Stop(ctx context.Context, ref AgentRef) error {
	return e.changeState(ctx, ref, false)
}

func (e *engine) Resume(ctx context.Context, ref AgentRef) error {
	return e.changeState(ctx, ref, true)
}

func (e *engine) changeState(ctx context.Context, ref AgentRef, resume bool) error {
	if err := e.begin(); err != nil {
		return err
	}
	defer e.work.Done()
	a, err := e.lookup(ref)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.options.Store.Load(ctx, ref)
	if err != nil {
		return err
	}
	next := record.Checkpoint
	if resume {
		if next.State != Stopped && a.failure == "" {
			return ErrInvalidState
		}
		next.State, next.ResumeRequested, next.Failure = Waiting, true, ""
	} else {
		if next.State == Stopped {
			return nil
		}
		next.State, next.ResumeRequested = Stopped, false
	}
	if _, err := e.options.Store.Commit(ctx, ref, record.Revision, next); err != nil {
		return err
	}
	a.failure = ""
	if resume {
		e.options.Wakeups.Notify(ref)
	} else if a.cancel != nil {
		a.cancel()
	}
	return nil
}

func (e *engine) Close(ctx context.Context) error {
	e.mu.Lock()
	if !e.closed {
		e.closed = true
		e.cancel()
		go func() {
			e.work.Wait()
			close(e.done)
		}()
	}
	e.mu.Unlock()
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *engine) begin() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return ErrClosed
	}
	e.work.Add(1)
	return nil
}

func (e *engine) lookup(ref AgentRef) (*agent, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, ok := e.agents[ref]
	if !ok {
		return nil, ErrNotFound
	}
	return a, nil
}
