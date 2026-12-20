package zeroloop

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/akzj/zeroloop/checkpoint"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/mailbox"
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
	mu      sync.Mutex
	cancel  context.CancelFunc
	failure string

	dispatchMu    sync.Mutex
	dispatched    bool
	wakeOnRelease bool
}

// New restores agent state and starts a dispatcher. Runnable agents execute
// in their own goroutines; there is no shared pool of execution slots.
// The supplied context controls initialization. Use Close to end the engine.
func New(ctx context.Context, options Options) (Engine, error) {
	if options.Model == nil || options.Handler == nil ||
		options.Store == nil || options.Mailbox == nil || options.Wakeups == nil {
		return nil, fmt.Errorf("%w: model, handler, store, mailbox and wakeups are required", ErrInvalid)
	}
	e := &engine{options: options, agents: make(map[AgentRef]*agent), done: make(chan struct{})}
	ready, err := e.restore(ctx)
	if err != nil {
		return nil, fmt.Errorf("restore agents: %w", err)
	}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	e.work.Add(1)
	go e.dispatch()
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
		// Run failures used to persist as stopped; reopen them as waiting so a
		// process restart does not keep a non-explicit stop parked.
		if record.Checkpoint.State == Stopped && record.Checkpoint.Failure != "" {
			next := record.Checkpoint
			next.State = Waiting
			if _, err := e.options.Store.Commit(ctx, ref, record.Revision, next, nil); err != nil {
				return nil, err
			}
			record.Checkpoint = next
			record.Revision++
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
		// A sticky run failure parks the agent until Resume or a new user event
		// clears Failure, so a restart does not tight-loop the same error.
		if checkpoint.Failure != "" && !checkpoint.ResumeRequested {
			return false, nil
		}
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
	if event.Kind == UserMessage || event.Kind == ExternalEvent {
		if err := e.clearRunFailure(ctx, ref); err != nil {
			return 0, err
		}
	}
	e.options.Wakeups.Notify(ref)
	return seq, nil
}

// clearRunFailure drops a sticky run error so a new inbound event can proceed.
// Explicitly stopped agents are left alone.
func (e *engine) clearRunFailure(ctx context.Context, ref AgentRef) error {
	record, err := e.options.Store.Load(ctx, ref)
	if err != nil || record.Checkpoint.State == Stopped || record.Checkpoint.Failure == "" {
		return err
	}
	next := record.Checkpoint
	next.Failure = ""
	_, err = e.options.Store.Commit(ctx, ref, record.Revision, next, nil)
	return err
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
	status, consumed, err := e.checkpointStatus(ctx, ref)
	if err != nil {
		if a.failure != "" {
			return Status{State: Waiting, Failure: a.failure}, nil
		}
		return Status{}, err
	}
	if counter, ok := e.options.Mailbox.(mailbox.PendingCounter); ok {
		status.Pending, err = counter.PendingCount(ctx, ref, consumed)
	} else {
		var pending []QueuedEvent
		pending, err = e.options.Mailbox.ReadAfter(ctx, ref, consumed)
		status.Pending = len(pending)
	}
	if err != nil {
		return Status{}, err
	}
	if a.failure != "" {
		status.Failure = a.failure
	}
	return status, nil
}

func (e *engine) checkpointStatus(ctx context.Context, ref AgentRef) (Status, EventSeq, error) {
	if reader, ok := e.options.Store.(checkpoint.StatusReader); ok {
		return reader.ReadCheckpointStatus(ctx, ref)
	}
	record, err := e.options.Store.Load(ctx, ref)
	if err != nil {
		return Status{}, 0, err
	}
	cp := record.Checkpoint
	return Status{
		State: cp.State, Revision: record.Revision,
		ResumeRequested: cp.ResumeRequested, Failure: cp.Failure,
		ContextFrom: cp.ContextFrom, ContextUsage: cp.ContextUsage,
	}, cp.ConsumedThrough, nil
}

func (e *engine) Stop(ctx context.Context, ref AgentRef) error {
	return e.changeState(ctx, ref, false)
}

func (e *engine) Resume(ctx context.Context, ref AgentRef) error {
	return e.changeState(ctx, ref, true)
}

// ApplyActiveContext installs host-produced working memory and a keep-from
// cursor. The agent must be idle (waiting, no outstanding deliveries).
// The sequence immediately after the history tail keeps only working memory.
// Empty summary with fromSeq zero restores a full-history view.
func (e *engine) ApplyActiveContext(ctx context.Context, ref AgentRef, summary string, fromSeq history.Seq) error {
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
	if err := ctx.Err(); err != nil {
		return err
	}
	record, err := e.options.Store.Load(ctx, ref)
	if err != nil {
		return err
	}
	cp := record.Checkpoint
	// Checkpoint state is authoritative; cancel may still be set briefly after
	// accept parks the agent while the run unwinds.
	if cp.State != Waiting {
		return fmt.Errorf("%w: agent must be waiting to apply context (state %q)", ErrInvalidState, cp.State)
	}
	if len(cp.Deliveries) != 0 {
		return fmt.Errorf("%w: outstanding deliveries", ErrInvalidState)
	}
	return e.applyActiveContext(ctx, ref, record, summary, fromSeq)
}

// applyActiveContext is called under the agent lock.
func (e *engine) applyActiveContext(ctx context.Context, ref AgentRef, record AgentRecord, summary string, fromSeq history.Seq) error {
	cp := record.Checkpoint
	if summary == "" && fromSeq == 0 {
		// clear compact
	} else if fromSeq == 0 || cp.HistoryThrough == 0 || fromSeq-1 > cp.HistoryThrough {
		return fmt.Errorf("%w: context_from %d out of range (history_through %d)", ErrInvalid, fromSeq, cp.HistoryThrough)
	} else if summary == "" {
		return fmt.Errorf("%w: context summary is required when context_from is set", ErrInvalid)
	}
	next := cp
	next.ContextSummary = summary
	next.ContextFrom = fromSeq
	next.ModelState = nil
	next.ContextUsage = nil // The last measurement belonged to the old context.
	_, err := e.options.Store.Commit(ctx, ref, record.Revision, next, nil)
	return err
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
		if next.State != Stopped && next.Failure == "" && a.failure == "" {
			return ErrInvalidState
		}
		next.State, next.ResumeRequested, next.Failure = Waiting, true, ""
	} else {
		if next.State == Stopped {
			return nil
		}
		next.State, next.ResumeRequested, next.Failure = Stopped, false, ""
	}
	if _, err := e.options.Store.Commit(ctx, ref, record.Revision, next, nil); err != nil {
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
		// All runs have released ownership. Persist a clean checkpoint before the
		// process exits so a planned restart does not look like a mid-run crash:
		// Running with no leftover deliveries becomes Waiting; Running that still
		// has deliveries stays Running so reopen can replay them.
		return e.persistShutdownCheckpoint(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// persistShutdownCheckpoint writes durable agent state after all runs stop.
func (e *engine) persistShutdownCheckpoint(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	refs, err := e.options.Store.ListAgents(ctx)
	if err != nil {
		return err
	}
	var first error
	for _, ref := range refs {
		if err := e.parkIfCleanRunning(ctx, ref); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (e *engine) parkIfCleanRunning(ctx context.Context, ref AgentRef) error {
	record, err := e.options.Store.Load(ctx, ref)
	if err != nil {
		return err
	}
	if record.Checkpoint.State != Running || len(record.Checkpoint.Deliveries) != 0 {
		return nil
	}
	next := record.Checkpoint
	next.State = Waiting
	_, err = e.options.Store.Commit(ctx, ref, record.Revision, next, nil)
	return err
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
