package engine

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"

	"sync"
	"sync/atomic"
	"time"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

type engine struct {
	instance string
	sequence atomic.Uint64
	options  Options
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	work     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	agents map[AgentRef]*agent
	active int
	wake   chan struct{}
}

type agent struct {
	activity protocol.AgentState // protected by mu
	mu       sync.Mutex
	cancel   context.CancelFunc
	failure  string

	// Protected by the engine mutex. Short API operations borrow the same
	// record as the runner so same-Agent changes remain serialized.
	users      int
	dispatched bool
	admitted   bool
}

// New starts one dispatcher. The store owns readiness across restarts.
func New(ctx context.Context, options Options) (Engine, error) {
	if options.Model == nil || options.Handler == nil || options.Store == nil || options.MaxActive < 0 {
		return nil, fmt.Errorf("%w: model, handler, store and a nonnegative active limit are required", ErrInvalid)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.MaxActive == 0 {
		options.MaxActive = 32
	}
	if _, err := options.Store.ListRunnable(ctx, 1); err != nil {
		return nil, fmt.Errorf("read runnable agents: %w", err)
	}
	e := &engine{instance: rand.Text(), options: options, agents: make(map[AgentRef]*agent), done: make(chan struct{}), wake: make(chan struct{}, 1)}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	e.work.Add(1)
	go e.dispatch()
	e.notify()
	return e, nil
}

func (e *engine) reportState(ref AgentRef, state protocol.AgentState) {
	if observe := e.options.OnStateChange; observe != nil {
		observe(protocol.AgentStateChange{Instance: e.instance, Sequence: e.sequence.Add(1), AgentRef: ref, State: state})
	}
}

// setActivityLocked serializes live transitions with status snapshots and Stop.
func (e *engine) setActivityLocked(ref AgentRef, a *agent, activity protocol.AgentState) {
	if a.activity != activity {
		a.activity = activity
		e.reportState(ref, activity)
	}
}

func (e *engine) notify() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *engine) borrow(ref AgentRef) *agent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.borrowLocked(ref)
}

func (e *engine) borrowLocked(ref AgentRef) *agent {
	a := e.agents[ref]
	if a == nil {
		a = &agent{}
		e.agents[ref] = a
	}
	a.users++
	return a
}

func (e *engine) release(ref AgentRef, a *agent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.releaseLocked(ref, a)
}

func (e *engine) releaseLocked(ref AgentRef, a *agent) {
	a.users--
	if a.users == 0 {
		delete(e.agents, ref)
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
	return e.options.Store.CreateAgent(ctx, ref, Checkpoint{State: Idle})
}

func (e *engine) Post(ctx context.Context, ref AgentRef, event Event) (EventSeq, error) {
	if err := e.begin(); err != nil {
		return 0, err
	}
	defer e.work.Done()
	if err := validateEvent(event); err != nil {
		return 0, err
	}
	a := e.borrow(ref)
	defer e.release(ref, a)
	a.mu.Lock()
	defer a.mu.Unlock()
	seq, err := e.options.Store.Append(ctx, ref, event)
	if err == nil {
		e.notify()
	}
	return seq, err
}

func (e *engine) RequestCompact(ctx context.Context, ref AgentRef) error {
	if err := e.begin(); err != nil {
		return err
	}
	defer e.work.Done()
	if e.options.UpdateContext == nil {
		return ErrInvalidState
	}
	a := e.borrow(ref)
	defer e.release(ref, a)
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.loadRuntime(ctx, ref)
	if err != nil {
		return err
	}
	cp := record.Checkpoint
	if cp.State == Stopped || cp.Failure != "" || cp.Recovery != nil {
		return ErrInvalidState
	}
	if cp.CompactRequested || a.activity == protocol.AgentCompacting {
		return nil
	}
	if cp.HistoryThrough == 0 {
		return ErrNotFound
	}
	cp.CompactRetryAt = time.Time{}
	cp.CompactRequested = true
	if _, err = e.options.Store.Commit(ctx, ref, record.Revision, cp, nil); err == nil {
		e.notify()
	}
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

func (e *engine) Status(ctx context.Context, ref AgentRef) (Status, error) {
	if err := e.begin(); err != nil {
		return Status{}, err
	}
	defer e.work.Done()
	a := e.borrow(ref)
	defer e.release(ref, a)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	var status Status
	var err error
	if reader, ok := e.options.Store.(checkpoint.SnapshotReader); ok {
		status, err = reader.ReadSnapshot(ctx, ref)
	} else {
		var consumed EventSeq
		status, consumed, err = e.checkpointStatus(ctx, ref)
		if err == nil {
			status.Pending, err = e.options.Store.PendingCount(ctx, ref, consumed)
		}
	}
	status.Instance, status.Sequence = e.instance, e.sequence.Add(1)
	if status.State == Running {
		status.Activity = a.activity
		if status.Activity == "" {
			// Interrupted and deferred deliveries retain the checkpoint claim
			// while waiting for dispatch. No model or tool is active yet.
			status.Activity = protocol.AgentIdle
		}
	}
	if err != nil {
		if a.failure != "" {
			status.State, status.Failure = Idle, a.failure
			return status, nil
		}
		return status, err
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
	record, err := e.loadRuntime(ctx, ref)
	if err != nil {
		return Status{}, 0, err
	}
	cp := record.Checkpoint
	return Status{
		Recovery: cp.Recovery, FailureCode: cp.FailureCode, HistoryThrough: cp.HistoryThrough, Deliveries: len(cp.Deliveries), State: cp.State, Revision: record.Revision,
		CompactRetryAt: cp.CompactRetryAt, StopReason: cp.StopReason, RetryAfter: cp.RetryAfter, ResumeRequested: cp.ResumeRequested, Failure: cp.Failure,
		ContextVersion: cp.ContextVersion, ContextUsage: cp.ContextUsage,
	}, cp.ConsumedThrough, nil
}

func (e *engine) Stop(ctx context.Context, ref AgentRef) error {
	return e.changeState(ctx, ref, false, 0, false)
}

func (e *engine) Resume(ctx context.Context, ref AgentRef) error {
	return e.changeState(ctx, ref, true, 0, false)
}

// ApplyActiveContext adjusts the model view while the Agent is waiting.
func (e *engine) ApplyActiveContext(ctx context.Context, ref AgentRef, summary string, remove []history.Seq) error {
	if err := e.begin(); err != nil {
		return err
	}
	defer e.work.Done()
	a := e.borrow(ref)
	defer e.release(ref, a)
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
	if cp.State != Idle {
		return fmt.Errorf("%w: agent must be idle to apply context (state %q)", ErrInvalidState, cp.State)
	}
	if len(cp.Deliveries) != 0 {
		return fmt.Errorf("%w: outstanding deliveries", ErrInvalidState)
	}
	_, err = e.applyActiveContext(ctx, ref, record, summary, remove)
	return err
}

// applyActiveContext is called under the agent lock.
func (e *engine) applyActiveContext(ctx context.Context, ref AgentRef, record AgentRecord, summary string, remove []history.Seq) (Checkpoint, error) {
	next := record.Checkpoint
	if len(remove) != 0 {
		entries, err := e.modelInput(ref, next).History.ReadAfter(ctx, 0)
		if err != nil {
			return Checkpoint{}, err
		}
		protected := modelcontext.ProtectedEntries(entries, next.LastModelInputThrough)
		for _, seq := range remove {
			if seq == 0 || seq > next.HistoryThrough {
				return Checkpoint{}, fmt.Errorf("%w: removed history sequence %d outside history through %d", ErrInvalid, seq, next.HistoryThrough)
			}
			if reason := protected[seq]; reason != "" {
				return Checkpoint{}, fmt.Errorf("%w: cannot remove history sequence %d (%s)", ErrInvalid, seq, reason)
			}
		}
	}
	if summary == "" && len(remove) == 0 {
		next.SnapshotRef = nil
	} else {
		next.SnapshotRef = &history.Selection{Through: next.HistoryThrough, Retained: next.SnapshotRef.Active(next.HistoryThrough).Without(remove)}
	}
	next.ContextNotes = ""
	if capture := e.options.ContextNotes; capture != nil && (summary != "" || len(remove) != 0) {
		notes, err := capture(ctx, ref)
		if err != nil {
			return Checkpoint{}, err
		}
		next.ContextNotes = notes
	}
	next.ContextVersion++
	next.ContextSummary = summary
	if project := e.options.ProjectModelState; project != nil && (summary != "" || len(remove) > 0) {
		next.ModelState = project(next.ModelState, next.SnapshotRef.Retained)
	} else {
		next.ModelState = nil
	}
	next.ContextUsage = nil // The last measurement belonged to the old context.
	if _, err := e.options.Store.Commit(ctx, ref, record.Revision, next, nil); err != nil {
		return Checkpoint{}, err
	}
	return next, nil
}

// SetArchived persists the lifecycle fence before cancelling any active run.
// Removing a fence does not grant permission to run.
func (e *engine) SetArchived(ctx context.Context, ref AgentRef, archive bool, version uint64) error {
	if version == 0 {
		return ErrInvalid
	}
	return e.changeState(ctx, ref, false, version, archive)
}

func (e *engine) changeState(ctx context.Context, ref AgentRef, resume bool, version uint64, archive bool) error {
	if err := e.begin(); err != nil {
		return err
	}
	defer e.work.Done()
	a := e.borrow(ref)
	defer e.release(ref, a)
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.loadRuntime(ctx, ref)
	if err != nil {
		return err
	}
	next := record.Checkpoint
	if version != 0 {
		if version == next.LifecycleVersion && archive == next.ArchiveFence {
			return nil
		}
		if version <= next.LifecycleVersion || archive == next.ArchiveFence || (!archive && version != next.LifecycleVersion+1) {
			return ErrConflict
		}
		next.ArchiveFence, next.LifecycleVersion = archive, version
	} else if next.ArchiveFence {
		return ErrInvalidState
	}
	if resume {
		if next.State != Stopped && next.Failure == "" && a.failure == "" && !(next.State == Idle && (next.Recovery != nil || !next.CompactRetryAt.IsZero())) {
			return ErrInvalidState
		}
		if next.StopReason == "run_tokens" || next.StopReason == "run_seconds" {
			next.RunStarted = time.Time{}
		}
		next.CompactRetryAt = time.Time{}
		next.StopReason, next.RetryAfter = "", time.Time{}
		next.State, next.ResumeRequested, next.Failure = Idle, !next.PausedIdle && !next.CompactOnly, ""
		next.PausedIdle = false
		next.FailureCode = ""
		if next.Recovery != nil {
			next.Recovery.Next = time.Time{}
		}
	} else {
		if version == 0 && next.State == Stopped && next.StopReason == "" {
			return nil
		}
		next.CompactRetryAt = time.Time{}
		next.StopReason, next.RetryAfter = "", time.Time{}
		if next.State != Stopped || version == 0 {
			next.PausedIdle = (next.State == Idle && !next.ResumeRequested && next.Failure == "" && next.Recovery == nil && len(next.Deliveries) == 0) || next.CompactOnly
		}
		if version != 0 || next.FailureNoticeCode == "model_recovering" {
			next.FailureNoticeID, next.FailureNoticeCode = "", ""
			next.RetryAfter = time.Time{}
		}
		next.Recovery = nil
		next.FailureCode = ""
		next.CompactRequested, next.CompactOnly = false, false
		next.State, next.ResumeRequested, next.Failure = Stopped, false, ""
		if version != 0 {
			next.Failure, next.FailureCode = record.Checkpoint.Failure, record.Checkpoint.FailureCode
		}
	}
	if _, err := e.options.Store.Commit(ctx, ref, record.Revision, next, nil); err != nil {
		return err
	}
	a.failure = ""
	if resume {
		e.reportState(ref, protocol.AgentIdle)
		e.notify()
	} else {
		if a.cancel != nil {
			a.cancel()
		}
		e.reportState(ref, protocol.AgentStopped)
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
