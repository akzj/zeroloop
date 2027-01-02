package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	jitter "math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

// dispatch admits work only when a runtime slot is free. Readiness remains
// on disk until the Agent parks, is stopped, or records a run failure.
func (e *engine) dispatch() {
	defer e.work.Done()
	recheck := time.NewTicker(time.Second)
	defer recheck.Stop()
	for {
		select {
		case <-e.ctx.Done():
			return
		case <-e.wake:
		case <-recheck.C:
		}
		e.mu.Lock()
		full := e.active >= e.options.MaxActive
		e.mu.Unlock()
		if full {
			continue
		}
		refs, err := e.options.Store.ListRunnable(e.ctx, e.options.MaxActive)
		if err != nil {
			continue
		}
		for _, ref := range refs {
			e.mu.Lock()
			if e.closed || e.active >= e.options.MaxActive {
				e.mu.Unlock()
				break
			}
			a := e.borrowLocked(ref)
			if a.dispatched {
				e.releaseLocked(ref, a)
				e.mu.Unlock()
				continue
			}
			a.dispatched = true
			e.active++
			e.work.Add(1)
			e.mu.Unlock()
			go e.runDispatched(ref, a)
		}
	}
}

func (e *engine) runDispatched(ref AgentRef, a *agent) {
	defer e.work.Done()
	recheck := false
	defer func() {
		e.mu.Lock()
		a.admitted = false
		a.dispatched = false
		e.active--
		e.releaseLocked(ref, a)
		e.mu.Unlock()
		if recheck {
			e.notify()
		}
	}()
	if !e.admit(ref, a) {
		return
	}
	ctx, healthy := e.claim(ref, a)
	if ctx == nil {
		recheck = healthy
		return
	}
	err := e.run(ctx, ref, a)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		if budget := runBudget(ctx); budget != nil && budget.reason != "" {
			record, err := e.running(ctx, ref)
			if err == nil {
				cp := record.Checkpoint
				cp.State, cp.StopReason, cp.RetryAfter = Stopped, budget.reason, budget.retry
				if _, err = e.options.Store.Commit(ctx, ref, record.Revision, cp, nil); err == nil {
					e.reportState(ref, protocol.AgentStopped)
					recheck = true
				}
			}
		} else if errors.Is(err, ErrRetryDelivery) {
			recheck = e.deferDelivery(ctx, ref) == nil
			if recheck {
				e.reportState(ref, protocol.AgentIdle)
			}
		} else {
			recheck = e.failLocked(ref, a, err)
		}
	} else {
		recheck = true
	}
	a.cancel()
	a.cancel = nil
	a.activity = ""
}

// claim acquires ownership with the same lock used by mailbox and lifecycle operations.
func (e *engine) claim(ref AgentRef, a *agent) (context.Context, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e.ctx.Err() != nil {
		return nil, false
	}
	record, err := e.loadRuntime(e.ctx, ref)
	if err != nil {
		return nil, false
	}
	cp := record.Checkpoint
	if cp.ArchiveFence {
		return nil, false
	}
	if time.Now().Before(cp.RetryAfter) || time.Now().Before(cp.CompactRetryAt) {
		return nil, false
	}
	if cp.FailureNoticeID != "" {
		a.mu.Unlock()
		recheck := e.deliverFailureNotice(ref, a, cp.FailureNoticeID, cp.FailureNoticeCode)
		a.mu.Lock()
		return nil, recheck
	}
	if cp.State == Stopped && cp.StopReason != "" && !cp.RetryAfter.IsZero() {
		cp.State, cp.ResumeRequested, cp.StopReason, cp.RetryAfter = Idle, !cp.CompactOnly, "", time.Time{}
	}
	if cp.State == Stopped || cp.Failure != "" || (cp.Recovery != nil && time.Now().Before(cp.Recovery.Next)) {
		return nil, true
	}
	if cp.State != Running || cp.RunStarted.IsZero() {
		if cp.RunStarted.IsZero() {
			cp.RunStarted = time.Now().UTC()
		}
		if cp.State != Running {
			pending, err := e.options.Store.PendingCount(e.ctx, ref, cp.ConsumedThrough)
			if err != nil {
				return nil, false
			}
			cp.CompactOnly = cp.CompactRequested && !cp.ResumeRequested && pending == 0
			if !cp.CompactRequested && !cp.ResumeRequested && pending == 0 {
				return nil, true
			}
			cp.CompactRetryAt = time.Time{}
			cp.State, cp.ResumeRequested = Running, false
		}
		if _, err := e.options.Store.Commit(e.ctx, ref, record.Revision, cp, nil); err != nil {
			return nil, e.failLocked(ref, a, fmt.Errorf("claim agent: %w", err))
		}
	}
	ctx, cancel := context.WithCancel(e.ctx)
	a.cancel = cancel
	if len(cp.Deliveries) == 0 && !cp.CompactOnly && !cp.ParkAfterDelivery {
		e.setActivityLocked(ref, a, protocol.AgentThinking)
	}
	return context.WithValue(ctx, budgetKey{}, &budgetState{started: cp.RunStarted}), true
}

func (e *engine) deferCompaction(ctx context.Context, ref AgentRef, a *agent, until time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := e.running(ctx, ref)
	if err != nil {
		return err
	}
	cp := r.Checkpoint
	cp.State, cp.ResumeRequested = Idle, true
	if !cp.CompactRequested {
		cp.CompactRetryAt = until.UTC()
	}
	if _, err = e.options.Store.Commit(ctx, ref, r.Revision, cp, nil); err == nil {
		if cp.CompactRequested {
			e.reportState(ref, protocol.AgentIdle)
		} else {
			e.reportState(ref, protocol.AgentRecovering)
		}
	}
	return err
}

func (e *engine) deferDelivery(ctx context.Context, ref AgentRef) error {
	record, err := e.running(ctx, ref)
	if err != nil {
		return err
	}
	next := record.Checkpoint
	next.RetryAfter = time.Now().UTC().Add(time.Second)
	_, err = e.options.Store.Commit(ctx, ref, record.Revision, next, nil)
	return err
}

func (e *engine) run(ctx context.Context, ref AgentRef, a *agent) error {
	for turn := uint64(1); ctx.Err() == nil; turn++ {
		if err := e.deliver(ctx, ref, a, true); err != nil {
			return fmt.Errorf("deliver output: %w", err)
		}
		prepared, err := e.prepare(ctx, ref, a)
		if err != nil {
			return fmt.Errorf("checkpoint before model: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if prepared.Checkpoint.State == Idle {
			return nil
		}
		input := e.modelInput(ref, prepared.Checkpoint)
		if prepared.Checkpoint.Recovery == nil {
			var deferred time.Time
			hookCtx := context.WithValue(ctx, compactDelayKey{}, func(until time.Time) { deferred = until })
			input = e.updateContext(hookCtx, ref, a, prepared)
			if !deferred.IsZero() && !prepared.Checkpoint.CompactRequested && !BudgetPaused(ctx) {
				return e.deferCompaction(ctx, ref, a, deferred)
			}
		} else {
			input.RecoveryProbe = true
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if BudgetPaused(ctx) {
			return ErrInvalidState
		}
		if prepared.Checkpoint.CompactRequested {
			if err := e.finishCompact(ctx, ref, a); err != nil {
				return err
			}
			if prepared.Checkpoint.CompactOnly {
				return nil
			}
		}
		input.ManualCompact = false
		input.Turn = turn
		activity := func(responding bool) {
			state := protocol.AgentThinking
			if responding {
				state = protocol.AgentResponding
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if ctx.Err() == nil {
				e.setActivityLocked(ref, a, state)
			}
		}
		activity(false)
		generationStart := time.Now()
		output, err := e.options.Model.Generate(context.WithValue(ctx, responseContextKey{}, activity), input)
		output.ModelDuration = time.Since(generationStart)
		if BudgetPaused(ctx) {
			return ErrInvalidState
		}
		if traceErr := e.recordExchange(ctx, ref, a, output.Exchange); traceErr != nil && err == nil {
			return fmt.Errorf("record model exchange: %w", traceErr)
		}
		if err != nil {
			return fmt.Errorf("generate model response: %w", err)
		}
		endsTurn, err := e.accept(ctx, ref, a, input.History.Through(), output)
		if err != nil {
			return fmt.Errorf("commit model response: %w", err)
		}
		// Deliver text/tool calls from this turn before checking for idle.
		if err := e.deliver(ctx, ref, a, false); err != nil {
			return fmt.Errorf("deliver output: %w", err)
		}
		if endsTurn {
			parked, err := e.parkIfIdle(ctx, ref, a)
			if err != nil {
				return err
			}
			if parked {
				return nil
			}
		}
	}
	return ctx.Err()
}

// A manual-only activation never generates a chat turn. Pending mail arriving
// during compaction keeps the agent runnable for its next dispatch.
func (e *engine) finishCompact(ctx context.Context, ref AgentRef, a *agent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.running(ctx, ref)
	if err != nil {
		return err
	}
	cp := record.Checkpoint
	if cp.CompactOnly {
		pending, err := e.options.Store.PendingCount(ctx, ref, cp.ConsumedThrough)
		if err != nil {
			return err
		}
		if pending == 0 {
			cp.RunStarted = time.Time{}
			cp.State = Idle
		}
	}
	cp.CompactOnly, cp.CompactRequested = false, false
	if _, err = e.options.Store.Commit(ctx, ref, record.Revision, cp, nil); err != nil {
		return err
	}
	if cp.State == Idle {
		e.reportState(ref, protocol.AgentIdle)
	}
	return nil
}

func (e *engine) updateContext(ctx context.Context, ref AgentRef, a *agent, record AgentRecord) ModelInput {
	cp := record.Checkpoint
	input := e.modelInput(ref, cp)
	update := e.options.UpdateContext
	if update == nil || len(cp.Deliveries) != 0 || (cp.ContextUsage == nil && !cp.CompactRequested) {
		return input
	}
	var usage modelcontext.Usage
	if cp.ContextUsage != nil {
		usage = *cp.ContextUsage
	}
	input.ManualCompact = cp.CompactRequested
	compacting := false
	setCompacting := func(active bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if active == compacting {
			return
		}
		compacting = active

		if ctx.Err() != nil {
			return
		}
		if active {
			e.setActivityLocked(ref, a, protocol.AgentCompacting)
		} else {
			a.activity = ""
		}
	}
	defer setCompacting(false)
	update(context.WithValue(ctx, compactionContextKey{}, setCompacting), input, &usage, func(summary string, remove []history.Seq) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		current, err := e.running(ctx, ref)
		if err != nil {
			return err
		}
		// The prepared record includes the model state, pinned by this revision.
		if current.Revision != record.Revision {
			return fmt.Errorf("%w: checkpoint changed during context update", ErrConflict)
		}
		next, err := e.applyActiveContext(ctx, ref, record, summary, remove)
		if err == nil {
			input = e.modelInput(ref, next)
		}
		return err
	})
	return input
}

func (e *engine) prepare(ctx context.Context, ref AgentRef, a *agent) (AgentRecord, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.options.Store.Load(ctx, ref)
	if err == nil && record.Checkpoint.State != Running {
		return AgentRecord{}, ErrInvalidState
	}
	if err != nil {
		return AgentRecord{}, err
	}
	next := record.Checkpoint
	// A restart or a lost ACK can interrupt the gap between accept and Park.
	if next.ParkAfterDelivery && !next.CompactRequested {
		parked, err := e.options.Store.Park(ctx, ref, record.Revision)
		if err != nil {
			return AgentRecord{}, err
		}
		if parked {
			e.reportState(ref, protocol.AgentIdle)
			return AgentRecord{Checkpoint: checkpoint.Checkpoint{State: Idle}}, nil
		}
	}
	next.ParkAfterDelivery = false
	events, err := e.options.Store.ReadAfter(ctx, ref, next.ConsumedThrough)
	if err != nil {
		return AgentRecord{}, err
	}
	if len(events) > 0 {
		next.CompactOnly = false
	}
	messages := make([]Message, 0, len(events))
	for _, event := range events {
		if event.Seq <= next.ConsumedThrough {
			return AgentRecord{}, fmt.Errorf("%w: unordered mailbox sequence %d", ErrConflict, event.Seq)
		}
		if err := validateEvent(event.Event); err != nil {
			return AgentRecord{}, err
		}
		if event.Kind == ToolResult {
			resultID, known := next.ToolCalls[event.CallID]
			if !known || resultID != "" {
				return AgentRecord{}, fmt.Errorf("%w: unexpected result for tool call %q", ErrConflict, event.CallID)
			}
			next.ToolCalls[event.CallID] = event.ID
		} else {
			next.SourceEventID = event.ID
			if event.OriginID != "" {
				next.SourceEventID = event.OriginID
			}
		}
		messages = append(messages, Message{
			At: event.ReceivedAt, Kind: event.Kind, EventID: event.ID, EventSeq: event.Seq,
			WorkspaceSeq: event.WorkspaceSeq, AgentSeq: event.AgentSeq,
			CallID: event.CallID, Payload: event.Payload,
		})
		next.ConsumedThrough = event.Seq
	}
	next.HistoryThrough += history.Seq(len(messages))
	commit := next
	if _, ok := e.options.Store.(checkpoint.RuntimeReader); ok {
		commit.ModelState = nil
		commit.PreserveModelState = true
	}
	revision, err := e.options.Store.Commit(ctx, ref, record.Revision, commit, messages)
	if err != nil {
		return AgentRecord{}, err
	}
	return AgentRecord{Revision: revision, Checkpoint: next}, nil
}

func (e *engine) modelInput(ref AgentRef, cp Checkpoint) ModelInput {
	var notes string
	if e.options.ContextNotes != nil {
		notes = cp.ContextNotes
	}
	return ModelInput{
		SourceEventID:         cp.SourceEventID,
		ContextNotes:          notes,
		Agent:                 ref,
		History:               modelcontext.Snapshot(e.options.Store, ref, cp.HistoryThrough, cp.SnapshotRef),
		ModelStateVersion:     cp.ModelStateVersion,
		ModelState:            cp.ModelState,
		ContextSummary:        cp.ContextSummary,
		LastModelInputThrough: cp.LastModelInputThrough,
	}
}

func (e *engine) accept(ctx context.Context, ref AgentRef, a *agent, inputThrough history.Seq, output ModelOutput) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.running(ctx, ref)
	if err != nil {
		return false, err
	}
	next := record.Checkpoint
	if !validPayload(output.ModelState) {
		return false, fmt.Errorf("%w: invalid model state JSON", ErrModelProtocol)
	}
	if inputThrough != next.HistoryThrough || inputThrough < next.LastModelInputThrough {
		return false, fmt.Errorf("%w: model input history changed", ErrConflict)
	}
	next.LastModelInputThrough = inputThrough
	next.PreserveModelState = false
	next.ModelStateVersion = output.ModelStateVersion
	next.ModelState = output.ModelState
	next.ContextUsage = output.Usage
	next.LastExchange = modelExchange(output.Exchange)
	next.ClearExchange = next.LastExchange == nil
	if err := validateModelOutput(output); err != nil {
		return false, err
	}
	acceptedAt := time.Now().UTC()
	for i := range output.Messages {
		output.Messages[i].At = acceptedAt
		if err := appendOutput(&next, output.Messages[i], output.ModelDuration); err != nil {
			return false, err
		}
	}
	if next.Recovery != nil {
		next.Recovery = nil
		if e.options.ReportRunFailure != nil {
			next.FailureNoticeID, next.FailureNoticeCode = rand.Text(), "model_recovered"
		}
	}
	endsTurn := output.EndsTurn()
	next.ParkAfterDelivery = endsTurn
	_, err = e.options.Store.Commit(ctx, ref, record.Revision, next, output.Messages)
	return endsTurn, err
}

// parkIfIdle moves a completed turn into Idle once deliveries are flushed and
// the mailbox is empty. Returns false when pending events require another loop.
func (e *engine) parkIfIdle(ctx context.Context, ref AgentRef, a *agent) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.running(ctx, ref)
	if err != nil {
		return false, err
	}
	parked, err := e.options.Store.Park(ctx, ref, record.Revision)
	if parked && err == nil {
		e.reportState(ref, protocol.AgentIdle)
	}
	return parked, err
}

func validateModelOutput(out ModelOutput) error {
	if (len(out.Messages) == 0) != out.Silent {
		return fmt.Errorf("%w: missing or conflicting model output", ErrModelProtocol)
	}
	return nil
}

func (e *engine) recordExchange(ctx context.Context, ref AgentRef, a *agent, exchange modelcontext.Exchange) error {
	if len(exchange.Request) == 0 && len(exchange.Response) == 0 {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.loadRuntime(ctx, ref)
	if err != nil {
		return err
	}
	next := record.Checkpoint
	next.LastExchange = modelExchange(exchange)
	_, err = e.options.Store.Commit(ctx, ref, record.Revision, next, nil)
	return err
}

func modelExchange(exchange modelcontext.Exchange) *ModelExchange {
	if len(exchange.Request) == 0 && len(exchange.Response) == 0 {
		return nil
	}
	return &ModelExchange{Request: exchange.Request, Response: exchange.Response}
}

func appendOutput(next *Checkpoint, message Message, elapsed time.Duration) error {
	if !validPayload(message.Payload) || message.EventID != "" || message.EventSeq != 0 ||
		message.WorkspaceSeq != 0 || message.AgentSeq != 0 {
		return fmt.Errorf("%w: invalid output message", ErrModelProtocol)
	}
	switch message.Kind {
	case ToolCall:
		if message.CallID == "" || message.ToolName == "" {
			return fmt.Errorf("%w: tool call requires an ID and name", ErrModelProtocol)
		}
		if _, exists := next.ToolCalls[message.CallID]; exists {
			return fmt.Errorf("%w: duplicate tool call ID %q", ErrModelProtocol, message.CallID)
		}
		if next.ToolCalls == nil {
			next.ToolCalls = make(map[string]string)
		}
		next.ToolCalls[message.CallID] = ""
	case AssistantMessage:
	default:
		return fmt.Errorf("%w: invalid output kind %q", ErrModelProtocol, message.Kind)
	}

	next.HistoryThrough++
	next.Deliveries = append(next.Deliveries, Delivery{
		ModelDuration: elapsed, ID: strconv.FormatUint(uint64(next.HistoryThrough), 10), Message: message, SourceEventID: next.SourceEventID,
	})
	return nil
}

func (e *engine) loadRuntime(ctx context.Context, ref AgentRef) (AgentRecord, error) {
	if store, ok := e.options.Store.(checkpoint.RuntimeReader); ok {
		return store.LoadRuntime(ctx, ref)
	}
	return e.options.Store.Load(ctx, ref)
}

// running is called with the agent lock held. A stopped run's advisory
// cancellation becomes a hard fence against later checkpoint commits.
func (e *engine) running(ctx context.Context, ref AgentRef) (AgentRecord, error) {
	if err := ctx.Err(); err != nil {
		return AgentRecord{}, err
	}
	record, err := e.loadRuntime(ctx, ref)
	if err == nil && record.Checkpoint.State != Running {
		return AgentRecord{}, ErrInvalidState
	}
	return record, err
}

func (e *engine) deliver(ctx context.Context, ref AgentRef, a *agent, replay bool) error {
	for {
		a.mu.Lock()
		record, err := e.running(ctx, ref)
		a.mu.Unlock()
		if err == nil && record.Checkpoint.FailureNoticeID != "" {
			if !e.deliverFailureNotice(ref, a, record.Checkpoint.FailureNoticeID, record.Checkpoint.FailureNoticeCode) {
				return ErrRetryDelivery
			}
			continue
		}
		if errors.Is(err, ErrInvalidState) {
			return nil
		}
		if err != nil || len(record.Checkpoint.Deliveries) == 0 {
			return err
		}
		// On restart, a result can already be durable even though the handler
		// never got to acknowledge its delivery. A second read might now return
		// a different snapshot, or a rejected submission might now be accepted.
		if replay {
			replay = false
			changed, err := e.reconcileReceipts(ctx, ref, a)
			if err != nil {
				return err
			}
			if changed {
				continue
			}
		}
		queue := e.deliveryBatch(record.Checkpoint.Deliveries)
		activity := protocol.AgentResponding
		if queue[0].Message.Kind == ToolCall {
			activity = protocol.AgentExecuting
		}
		a.mu.Lock()
		if ctx.Err() == nil {
			e.setActivityLocked(ref, a, activity)
		}
		a.mu.Unlock()
		if len(queue) == 1 {
			if err := e.dispatchDelivery(ctx, ref, a, queue[0]); err != nil {
				return err
			}
			continue
		}
		var batch sync.WaitGroup
		failures := make([]error, len(queue))
		for i, d := range queue {
			batch.Go(func() { failures[i] = e.dispatchDelivery(ctx, ref, a, d) })
		}
		batch.Wait()
		if err := errors.Join(failures...); err != nil {
			return err
		}
	}
}

// Full execution batches must not block control requests for existing work.
func (e *engine) deliveryBatch(queue []Delivery) []Delivery {
	group, limit := e.options.DeliveryGroup, e.options.DeliveryLimit
	if group == nil || limit <= 0 || len(queue) < 2 {
		return queue[:1]
	}
	counts := map[string]int{}
	var batch []Delivery
	for _, d := range queue {
		key := group(d)
		if key == "" || d.SourceEventID != queue[0].SourceEventID {
			break
		}
		if counts[key] >= limit {
			continue
		}
		counts[key]++
		batch = append(batch, d)
	}
	if len(batch) == 0 {
		return queue[:1]
	}
	return batch
}

func (e *engine) reconcileReceipts(ctx context.Context, ref AgentRef, a *agent) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := e.running(ctx, ref)
	if err != nil {
		return false, err
	}
	cp := r.Checkpoint
	events, err := e.options.Store.ReadAfter(ctx, ref, cp.ConsumedThrough)
	if err != nil {
		return false, err
	}
	results := make(map[string]string)
	for _, event := range events {
		if event.Kind == ToolResult {
			results[event.CallID] = event.ID
		}
	}
	pending := slices.DeleteFunc(slices.Clone(cp.Deliveries), func(d Delivery) bool {
		return d.Message.Kind == ToolCall && results[d.Message.CallID] == d.ID+":result"
	})
	if len(pending) == len(cp.Deliveries) {
		return false, nil
	}
	cp.Deliveries = pending
	cp.RetryAfter = time.Time{}
	_, err = e.options.Store.Commit(ctx, ref, r.Revision, cp, nil)
	return true, err
}

// Remove only this successful delivery. Siblings can complete out of order
// and failures must retain their original IDs across restart.
func (e *engine) dispatchDelivery(ctx context.Context, ref AgentRef, a *agent, d Delivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.options.Handler.Handle(ctx, ref, d); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.running(ctx, ref)
	if err != nil {
		return err
	}
	next := record.Checkpoint
	index := slices.IndexFunc(next.Deliveries, func(item Delivery) bool { return item.ID == d.ID })
	if index < 0 {
		return ErrInvalidState
	}
	next.Deliveries = slices.Delete(slices.Clone(next.Deliveries), index, index+1)
	next.RetryAfter = time.Time{}
	_, err = e.options.Store.Commit(ctx, ref, record.Revision, next, nil)
	return err
}

func (e *engine) failLocked(ref AgentRef, a *agent, failure error) bool {
	if e.ctx.Err() != nil {
		return false
	}
	message := failure.Error()
	record, err := e.loadRuntime(e.ctx, ref)
	if err != nil {
		a.failure = message
		return false
	}
	// Keep the agent waiting so a restart or new event can continue without an
	// explicit Stop. Only Stop() parks an agent in stopped.
	next := record.Checkpoint
	next.CompactRequested, next.CompactOnly = false, false
	next.State, next.ResumeRequested, next.Failure = Idle, false, message
	var coded interface{ FailureCode() string }
	next.FailureCode = ""
	if errors.As(failure, &coded) {
		next.FailureCode = coded.FailureCode()
	}
	var temporary interface{ RecoveryDelay() time.Duration }
	recovering := errors.As(failure, &temporary)
	first := next.Recovery == nil
	if recovering {
		attempt := 1
		if !first {
			attempt = next.Recovery.Attempts + 1
		}
		minutes := [...]int{1, 2, 5, 10, 15}
		delay := time.Duration(minutes[min(attempt-1, len(minutes)-1)]) * time.Minute
		delay += time.Duration(jitter.Int64N(int64(delay / 10)))
		next.Recovery = &checkpoint.Recovery{Code: next.FailureCode, Attempts: attempt, Next: time.Now().UTC().Add(max(delay, temporary.RecoveryDelay()))}
		next.Failure, next.ResumeRequested = "", true
	} else {
		next.Recovery = nil
	}
	if e.options.ReportRunFailure != nil && (!recovering || first) {
		next.FailureNoticeID = rand.Text()
		// New inbox events may clear Failure before the notice is acknowledged.
		next.FailureNoticeCode = next.FailureCode
		if recovering {
			next.FailureNoticeCode = "model_recovering"
		}
		next.RetryAfter = time.Time{}
	}
	if _, err := e.options.Store.Commit(e.ctx, ref, record.Revision, next, nil); err != nil {
		a.failure = message
		return false
	}
	a.failure = ""
	if recovering {
		e.reportState(ref, protocol.AgentRecovering)
	} else {
		e.reportState(ref, protocol.AgentFailed)
	}
	return true
}

func (e *engine) deliverFailureNotice(ref AgentRef, a *agent, id, code string) bool {
	var err error
	if report := e.options.ReportRunFailure; report != nil {
		err = report(e.ctx, ref, id, code)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	current, loadErr := e.loadRuntime(e.ctx, ref)
	if loadErr != nil {
		return false
	}
	next := current.Checkpoint
	if next.FailureNoticeID != id {
		return true
	}
	if err != nil {
		next.RetryAfter = time.Now().UTC().Add(time.Second)
	} else {
		next.FailureNoticeID, next.FailureNoticeCode = "", ""
		next.RetryAfter = time.Time{}
	}
	_, commitErr := e.options.Store.Commit(e.ctx, ref, current.Revision, next, nil)
	return err == nil && commitErr == nil
}
