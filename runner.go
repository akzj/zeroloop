package zeroloop

import (
	"context"
	"fmt"
	"strconv"
)

func (e *engine) worker() {
	defer e.work.Done()
	for e.ctx.Err() == nil {
		ref, err := e.options.Wakeups.Next(e.ctx)
		if err != nil {
			return
		}
		a, err := e.lookup(ref)
		if err != nil {
			continue
		}
		ctx := e.claim(ref, a)
		if ctx == nil {
			continue
		}

		err = e.run(ctx, ref, a)
		a.mu.Lock()
		if err != nil && ctx.Err() == nil {
			e.failLocked(ref, a, err)
		}
		a.cancel()
		a.cancel = nil
		if a.wakeOnRelease {
			a.wakeOnRelease = false
			e.options.Wakeups.Notify(ref)
		}
		a.mu.Unlock()
	}
}

// claim serializes ownership with mailbox append and lifecycle changes.
func (e *engine) claim(ref AgentRef, a *agent) context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e.ctx.Err() != nil || a.failure != "" {
		return nil
	}
	if a.cancel != nil {
		a.wakeOnRelease = true
		return nil
	}
	record, err := e.options.Store.Load(e.ctx, ref)
	if err != nil {
		e.failLocked(ref, a, fmt.Errorf("load agent: %w", err))
		return nil
	}
	ready, err := e.runnable(e.ctx, ref, record.Checkpoint)
	if err != nil {
		e.failLocked(ref, a, fmt.Errorf("check readiness: %w", err))
		return nil
	}
	if !ready {
		return nil
	}
	if record.Checkpoint.State != Running {
		next := record.Checkpoint
		next.State, next.ResumeRequested = Running, false
		if _, err := e.options.Store.Commit(e.ctx, ref, record.Revision, next); err != nil {
			e.failLocked(ref, a, fmt.Errorf("claim agent: %w", err))
			return nil
		}
	}
	ctx, cancel := context.WithCancel(e.ctx)
	a.cancel = cancel
	return ctx
}

func (e *engine) run(ctx context.Context, ref AgentRef, a *agent) error {
	for ctx.Err() == nil {
		if err := e.deliver(ctx, ref, a); err != nil {
			return fmt.Errorf("deliver output: %w", err)
		}
		input, err := e.prepare(ctx, ref, a)
		if err != nil {
			return fmt.Errorf("checkpoint before model: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		output, err := e.options.Model.Generate(ctx, input)
		if err != nil {
			return fmt.Errorf("generate model response: %w", err)
		}
		waiting, err := e.accept(ctx, ref, a, output)
		if err != nil {
			return fmt.Errorf("commit model response: %w", err)
		}
		if waiting {
			return nil
		}
	}
	return ctx.Err()
}

func (e *engine) prepare(ctx context.Context, ref AgentRef, a *agent) (ModelInput, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.running(ctx, ref)
	if err != nil {
		return ModelInput{}, err
	}
	next := record.Checkpoint
	events, err := e.options.Mailbox.ReadAfter(ctx, ref, next.ConsumedThrough)
	if err != nil {
		return ModelInput{}, err
	}
	for _, event := range events {
		if event.Seq <= next.ConsumedThrough {
			return ModelInput{}, fmt.Errorf("%w: unordered mailbox sequence %d", ErrConflict, event.Seq)
		}
		if err := validateEvent(event.Event); err != nil {
			return ModelInput{}, err
		}
		if event.Kind == ToolResult {
			resultID, known := next.ToolCalls[event.CallID]
			if !known || resultID != "" {
				return ModelInput{}, fmt.Errorf("%w: unexpected result for tool call %q", ErrConflict, event.CallID)
			}
			next.ToolCalls[event.CallID] = event.ID
		}
		next.Messages = append(next.Messages, Message{
			Kind: event.Kind, EventID: event.ID, EventSeq: event.Seq,
			CallID: event.CallID, Payload: event.Payload,
		})
		next.ConsumedThrough = event.Seq
	}
	if _, err := e.options.Store.Commit(ctx, ref, record.Revision, next); err != nil {
		return ModelInput{}, err
	}
	return ModelInput{Agent: ref, Messages: next.Messages, ModelState: next.ModelState}, nil
}

func (e *engine) accept(ctx context.Context, ref AgentRef, a *agent, output ModelOutput) (bool, error) {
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
	next.ModelState = output.ModelState
	for _, message := range output.Messages {
		if err := appendOutput(&next, message, len(output.Messages)); err != nil {
			return false, err
		}
	}
	if len(output.Messages) == 1 && output.Messages[0].Kind == Wait {
		events, err := e.options.Mailbox.ReadAfter(ctx, ref, next.ConsumedThrough)
		if err != nil {
			return false, err
		}
		if len(events) == 0 {
			next.State = Waiting
		}
	}
	_, err = e.options.Store.Commit(ctx, ref, record.Revision, next)
	return next.State == Waiting, err
}

func appendOutput(next *Checkpoint, message Message, count int) error {
	if !validPayload(message.Payload) || message.EventID != "" || message.EventSeq != 0 {
		return fmt.Errorf("%w: invalid output message", ErrModelProtocol)
	}
	switch message.Kind {
	case Wait:
		if count != 1 {
			return fmt.Errorf("%w: wait must appear alone", ErrModelProtocol)
		}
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

	next.Messages = append(next.Messages, message)
	if message.Kind != Wait {
		next.Deliveries = append(next.Deliveries, Delivery{
			ID: strconv.Itoa(len(next.Messages)), Message: message,
		})
	}
	return nil
}

// running is called with the agent lock held. A stopped run's advisory
// cancellation becomes a hard fence against later checkpoint commits.
func (e *engine) running(ctx context.Context, ref AgentRef) (AgentRecord, error) {
	if err := ctx.Err(); err != nil {
		return AgentRecord{}, err
	}
	record, err := e.options.Store.Load(ctx, ref)
	if err == nil && record.Checkpoint.State != Running {
		return AgentRecord{}, ErrInvalidState
	}
	return record, err
}

func (e *engine) deliver(ctx context.Context, ref AgentRef, a *agent) error {
	for {
		a.mu.Lock()
		record, err := e.running(ctx, ref)
		a.mu.Unlock()
		if err != nil || len(record.Checkpoint.Deliveries) == 0 {
			return err
		}
		delivery := record.Checkpoint.Deliveries[0]
		if err := e.options.Handler.Handle(ctx, ref, delivery); err != nil {
			return err
		}
		if err := e.acknowledge(ctx, ref, a); err != nil {
			return err
		}
	}
}

func (e *engine) acknowledge(ctx context.Context, ref AgentRef, a *agent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.running(ctx, ref)
	if err != nil {
		return err
	}
	next := record.Checkpoint
	next.Deliveries = next.Deliveries[1:]
	_, err = e.options.Store.Commit(ctx, ref, record.Revision, next)
	return err
}

func (e *engine) failLocked(ref AgentRef, a *agent, failure error) {
	if e.ctx.Err() != nil {
		return
	}
	a.failure = failure.Error()
	record, err := e.options.Store.Load(e.ctx, ref)
	if err != nil {
		return
	}
	next := record.Checkpoint
	next.State, next.ResumeRequested, next.Failure = Stopped, false, a.failure
	if _, err := e.options.Store.Commit(e.ctx, ref, record.Revision, next); err == nil {
		a.failure = ""
	}
}
