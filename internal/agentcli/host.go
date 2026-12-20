package agentcli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/akzj/zeroloop"
)

type Host struct {
	executor Executor
	output   io.Writer

	mu     sync.Mutex
	jobs   []job
	seen   map[callKey]bool
	state  JobState
	notify chan struct{}
}

type job struct {
	key     callKey
	message zeroloop.Message
}

type callKey struct {
	ref zeroloop.AgentRef
	id  string
}

var (
	_ zeroloop.Handler = (*Host)(nil)
	_ Jobs             = (*Host)(nil)
	_ Recovery         = (*Host)(nil)
)

func NewHost(executor Executor, output io.Writer) *Host {
	return &Host{executor: executor, output: output, seen: make(map[callKey]bool), notify: make(chan struct{}, 1)}
}

// Recover prepares a result for each interrupted call that does not already
// have a durable result. Call before starting the engine or its shell worker.
func (h *Host) Recover(ref zeroloop.AgentRef, record zeroloop.AgentRecord, pending []zeroloop.QueuedEvent) []zeroloop.Event {
	hasResult := make(map[string]bool)
	for _, event := range pending {
		if event.Kind == zeroloop.ToolResult {
			hasResult[event.CallID] = true
		}
	}
	var unresolved []string
	for id, resultID := range record.Checkpoint.ToolCalls {
		h.seen[callKey{ref: ref, id: id}] = true
		if resultID == "" && !hasResult[id] {
			unresolved = append(unresolved, id)
		}
	}
	slices.Sort(unresolved)
	events := make([]zeroloop.Event, 0, len(unresolved))
	for _, id := range unresolved {
		events = append(events, resultEvent(id, BashResult{Error: "command was interrupted by the previous CLI shutdown"}))
	}
	return events
}

func (h *Host) Handle(_ context.Context, ref zeroloop.AgentRef, delivery zeroloop.Delivery) error {
	message := delivery.Message
	switch message.Kind {
	case zeroloop.AssistantMessage:
		var text string
		if err := json.Unmarshal(message.Payload, &text); err != nil {
			return fmt.Errorf("decode assistant text: %w", err)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		_, err := fmt.Fprintln(h.output, text)
		return err
	case zeroloop.ToolCall:
		h.enqueue(job{key: callKey{ref: ref, id: message.CallID}, message: message})
		return nil
	default:
		return fmt.Errorf("unexpected CLI output %q", message.Kind)
	}
}

func (h *Host) enqueue(job job) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen[job.key] {
		return
	}
	h.seen[job.key] = true
	h.jobs = append(h.jobs, job)
	h.state.Active++
	h.state.Revision++
	select {
	case h.notify <- struct{}{}:
	default:
	}
}

// Run executes jobs on a shared worker, then posts each result back to the agent.
func (h *Host) Run(ctx context.Context, poster Poster) {
	for ctx.Err() == nil {
		next, ok := h.dequeue()
		if !ok {
			select {
			case <-h.notify:
			case <-ctx.Done():
			}
			continue
		}
		result := h.execute(ctx, next.message)
		_, err := poster.Post(ctx, next.key.ref, resultEvent(next.key.id, result))
		h.mu.Lock()
		h.state.Active--
		h.state.Revision++
		if err != nil && ctx.Err() == nil && h.state.Err == nil {
			h.state.Err = fmt.Errorf("post Bash result %q: %w", next.key.id, err)
		}
		h.mu.Unlock()
	}
}

func (h *Host) dequeue() (job, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.jobs) == 0 {
		return job{}, false
	}
	next := h.jobs[0]
	h.jobs[0] = job{}
	h.jobs = h.jobs[1:]
	return next, true
}

func (h *Host) execute(ctx context.Context, message zeroloop.Message) BashResult {
	if message.ToolName != BashTool {
		return BashResult{Error: fmt.Sprintf("unknown tool %q", message.ToolName)}
	}
	var request BashRequest
	if err := json.Unmarshal(message.Payload, &request); err != nil || request.Command == "" {
		return BashResult{Error: "run_bash requires a nonempty command string"}
	}
	return h.executor.Execute(ctx, request)
}

func (h *Host) State() JobState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state
}

func resultEvent(callID string, result BashResult) zeroloop.Event {
	payload, _ := json.Marshal(result)
	return zeroloop.Event{
		ID: "bash-result:" + callID, Kind: zeroloop.ToolResult, CallID: callID, Payload: payload,
	}
}
