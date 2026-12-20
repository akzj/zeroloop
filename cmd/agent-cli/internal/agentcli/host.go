package agentcli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/akzj/zeroloop"
)

type HostOptions struct {
	// SyncWait is how long run_bash waits for completion before returning a
	// job_id. If the command finishes within SyncWait, the ToolResult is the
	// full stdout/stderr/exit payload (sync). Zero always returns job_id.
	SyncWait time.Duration
	// Color enables ANSI colors on developer tool traces when writing to a TTY.
	Color bool
	// Notify receives host-side observation events (tool traces, assistant text).
	Notify func(topic string, payload any)
	// ResolveAgent maps an agent_id to a mailbox ref for send_to. Optional until set.
	ResolveAgent func(agentID string) (zeroloop.AgentRef, bool)
}

type Host struct {
	executor Executor
	output   io.Writer
	options  HostOptions

	mu      sync.Mutex
	poster  Poster
	rootCtx context.Context
	seen    map[callKey]bool
	order   []string
	byID    map[string]*jobRecord
	state   JobState
	wg      sync.WaitGroup
}

type callKey struct {
	ref zeroloop.AgentRef
	id  string
}

type jobRecord struct {
	summary JobSummary
	stdout  *streamBuffer
	stderr  *streamBuffer
	cancel  context.CancelFunc
	callID  string
	agent   zeroloop.AgentRef
}

var (
	_ zeroloop.Handler = (*Host)(nil)
	_ Jobs             = (*Host)(nil)
	_ Recovery         = (*Host)(nil)
)

func NewHost(executor Executor, output io.Writer, options HostOptions) *Host {
	return &Host{
		executor: executor,
		output:   output,
		options:  options,
		// rootCtx falls back to Background until Run provides the real
		// lifecycle context. Handlers may fire before the Run goroutine has
		// executed past the assignment; a nil root would otherwise reject
		// jobs with a misleading "poster not configured" error.
		rootCtx: context.Background(),
		seen:    make(map[callKey]bool),
		byID:    make(map[string]*jobRecord),
	}
}

// SetPoster installs the mailbox writer used for tool results and job events.
func (h *Host) SetPoster(poster Poster) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.poster = poster
}

// SetResolveAgent installs the peer lookup used by send_to.
func (h *Host) SetResolveAgent(fn func(agentID string) (zeroloop.AgentRef, bool)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.options.ResolveAgent = fn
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
		payload, _ := json.Marshal(map[string]string{
			"error": "tool call was interrupted by the previous CLI shutdown",
		})
		events = append(events, zeroloop.Event{
			ID: "interrupted:" + id, Kind: zeroloop.ToolResult, CallID: id, Payload: payload,
		})
	}
	return events
}

func (h *Host) Handle(ctx context.Context, ref zeroloop.AgentRef, delivery zeroloop.Delivery) error {
	message := delivery.Message
	switch message.Kind {
	case zeroloop.AssistantMessage:
		var text string
		if err := json.Unmarshal(message.Payload, &text); err != nil {
			return fmt.Errorf("decode assistant text: %w", err)
		}
		h.mu.Lock()
		_, err := fmt.Fprintln(h.output, text)
		h.mu.Unlock()
		if err == nil {
			h.notify("assistant", map[string]string{"text": text})
		}
		return err
	case zeroloop.ToolCall:
		key := callKey{ref: ref, id: message.CallID}
		h.mu.Lock()
		if h.seen[key] {
			h.mu.Unlock()
			return nil
		}
		h.seen[key] = true
		h.mu.Unlock()
		switch message.ToolName {
		case BashTool:
			return h.startBash(ctx, ref, message)
		case ListJobsTool:
			h.logTool("jobs", message.CallID, "")
			return h.replyJSON(ctx, ref, message.CallID, "list-jobs:"+message.CallID, h.ListJobs())
		case ReadJobTool:
			var req JobReadRequest
			if err := json.Unmarshal(message.Payload, &req); err != nil || req.JobID == "" {
				h.logTool("read_job", message.CallID, "")
				return h.replyJSON(ctx, ref, message.CallID, "read-job:"+message.CallID, map[string]string{
					"error": "read_job requires job_id",
				})
			}
			snap, err := h.ReadJob(req)
			if err != nil {
				h.logTool("read_job", req.JobID, "")
				return h.replyJSON(ctx, ref, message.CallID, "read-job:"+message.CallID, map[string]string{
					"error": err.Error(),
				})
			}
			h.logTool("read_job", snap.JobID, snap.Name)
			return h.replyJSON(ctx, ref, message.CallID, "read-job:"+message.CallID, snap)
		case SendToTool:
			return h.sendTo(ctx, ref, message)
		default:
			h.logTool(message.ToolName, message.CallID, "")
			return h.replyJSON(ctx, ref, message.CallID, "unknown-tool:"+message.CallID, map[string]string{
				"error": fmt.Sprintf("unknown tool %q", message.ToolName),
			})
		}
	default:
		return fmt.Errorf("unexpected CLI output %q", message.Kind)
	}
}

func (h *Host) sendTo(ctx context.Context, from zeroloop.AgentRef, message zeroloop.Message) error {
	var req SendToRequest
	if err := json.Unmarshal(message.Payload, &req); err != nil || req.To == "" || req.Text == "" {
		h.logTool("send_to", message.CallID, "")
		return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, map[string]string{
			"error": "send_to requires nonempty to and text",
		})
	}
	h.logTool("send_to", message.CallID, req.To)
	fromID := string(from.AgentID)
	if req.To == UserID {
		line := fmt.Sprintf("[%s → user] %s", fromID, req.Text)
		h.mu.Lock()
		_, err := fmt.Fprintln(h.output, line)
		h.mu.Unlock()
		if err != nil {
			return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, map[string]string{"error": err.Error()})
		}
		// WebUI chat filters on send_to(to=user); do not also emit assistant.
		h.notify("send_to", map[string]string{"from": fromID, "to": UserID, "text": req.Text})
		return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, SendToResult{To: UserID, Status: "delivered"})
	}
	if req.To == fromID {
		return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, map[string]string{
			"error": "cannot send_to self",
		})
	}
	h.mu.Lock()
	resolve := h.options.ResolveAgent
	poster := h.poster
	h.mu.Unlock()
	if resolve == nil || poster == nil {
		return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, map[string]string{
			"error": "send_to peer routing is not configured",
		})
	}
	target, ok := resolve(req.To)
	if !ok {
		return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, map[string]string{
			"error": fmt.Sprintf("unknown agent %q", req.To),
		})
	}
	eventID := "send-to:" + message.CallID
	if _, err := poster.Post(ctx, target, zeroloop.Event{
		ID: eventID, Kind: zeroloop.ExternalEvent, Payload: MarshalRecvFrom(fromID, req.Text),
	}); err != nil {
		return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, map[string]string{
			"error": err.Error(),
		})
	}
	h.notify("send_to", map[string]string{"from": fromID, "to": req.To, "text": req.Text})
	return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, SendToResult{To: req.To, Status: "delivered"})
}

func (h *Host) startBash(ctx context.Context, ref zeroloop.AgentRef, message zeroloop.Message) error {
	var request BashRequest
	if err := json.Unmarshal(message.Payload, &request); err != nil || request.Command == "" || request.Name == "" {
		return h.replyJSON(ctx, ref, message.CallID, "bash-accept:"+message.CallID, map[string]string{
			"error": "run_bash requires nonempty name and command",
		})
	}
	jobID := newJobID()
	now := time.Now().UTC()
	limit := 64 * 1024
	rec := &jobRecord{
		summary: JobSummary{
			JobID:     jobID,
			Name:      request.Name,
			Status:    JobRunning,
			Command:   request.Command,
			CreatedAt: now,
			StartedAt: &now,
		},
		stdout: newStreamBuffer(limit),
		stderr: newStreamBuffer(limit),
		callID: message.CallID,
		agent:  ref,
	}
	h.mu.Lock()
	root := h.rootCtx
	poster := h.poster
	h.mu.Unlock()
	if poster == nil {
		return fmt.Errorf("host poster is not configured")
	}
	if root == nil {
		return fmt.Errorf("host has no root context")
	}
	jobCtx, cancel := context.WithCancel(root)
	rec.cancel = cancel

	h.mu.Lock()
	h.byID[jobID] = rec
	h.order = append(h.order, jobID)
	h.state.Active++
	h.state.Revision++
	h.mu.Unlock()
	h.logTool("bash", jobID, request.Name)

	waiter, err := h.executor.Start(jobCtx, request, rec.stdout, rec.stderr)
	if err != nil {
		cancel()
		h.finishRecord(jobID, nil, err.Error())
		return h.replyJSON(ctx, ref, message.CallID, "bash-result:"+message.CallID, h.completedPayload(jobID, true))
	}

	done := make(chan BashResult, 1)
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		defer cancel()
		done <- waiter.Wait()
	}()

	syncWait := h.options.SyncWait
	if syncWait < 0 {
		syncWait = 0
	}
	timer := time.NewTimer(syncWait)
	defer timer.Stop()
	select {
	case result := <-done:
		h.finishRecord(jobID, result.ExitCode, result.Error)
		return h.replyJSON(ctx, ref, message.CallID, "bash-result:"+message.CallID, h.completedPayload(jobID, true))
	case <-timer.C:
		accepted := JobAccepted{
			JobID: jobID, Name: request.Name, Status: JobRunning, Command: request.Command, Async: true,
		}
		if err := h.replyJSON(ctx, ref, message.CallID, "bash-accept:"+message.CallID, accepted); err != nil {
			cancel()
			return err
		}
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			result := <-done
			h.finishRecord(jobID, result.ExitCode, result.Error)
			h.postFinished(poster, rec)
		}()
		return nil
	}
}

func (h *Host) completedPayload(jobID string, sync bool) BashCompleted {
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.byID[jobID]
	if rec == nil {
		return BashCompleted{JobID: jobID, Status: JobStopped, Sync: sync, Error: "job missing"}
	}
	stdout, _ := rec.stdout.Slice(0, 0)
	stderr, _ := rec.stderr.Slice(0, 0)
	return BashCompleted{
		DurationMS: jobDurationMS(rec.summary),
		JobID:      jobID,
		Name:       rec.summary.Name,
		Status:     rec.summary.Status,
		ExitCode:   rec.summary.ExitCode,
		Error:      rec.summary.Error,
		Stdout:     stdout,
		Stderr:     stderr,
		Truncated:  rec.stdout.Truncated() || rec.stderr.Truncated(),
		Sync:       sync,
	}
}

func (h *Host) finishRecord(jobID string, exitCode *int, errText string) {
	finished := time.Now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.byID[jobID]
	if rec == nil || rec.summary.Status == JobStopped {
		return
	}
	rec.summary.Status = JobStopped
	rec.summary.FinishedAt = &finished
	rec.summary.ExitCode = exitCode
	rec.summary.Error = errText
	rec.summary.Truncated = rec.stdout.Truncated() || rec.stderr.Truncated()
	rec.summary.StdoutLen = rec.stdout.Len()
	rec.summary.StderrLen = rec.stderr.Len()
	if h.state.Active > 0 {
		h.state.Active--
	}
	h.state.Revision++
}

func jobDurationMS(summary JobSummary) *int64 {
	if summary.StartedAt == nil || summary.FinishedAt == nil || summary.FinishedAt.Before(*summary.StartedAt) {
		return nil
	}
	ms := summary.FinishedAt.Sub(*summary.StartedAt).Milliseconds()
	return &ms
}

func (h *Host) postFinished(poster Poster, rec *jobRecord) {
	h.mu.Lock()
	summary := rec.summary
	event := JobFinishedEvent{
		DurationMS:  jobDurationMS(summary),
		Type:        "job_finished",
		JobID:       summary.JobID,
		Name:        summary.Name,
		Status:      summary.Status,
		ExitCode:    summary.ExitCode,
		Error:       summary.Error,
		Truncated:   summary.Truncated,
		StdoutTotal: summary.StdoutLen,
		StderrTotal: summary.StderrLen,
	}
	agent := rec.agent
	postCtx := h.rootCtx
	h.mu.Unlock()
	payload, _ := json.Marshal(event)
	if postCtx == nil {
		postCtx = context.Background()
	}
	_, err := poster.Post(postCtx, agent, zeroloop.Event{
		ID: "job-finished:" + summary.JobID, Kind: zeroloop.ExternalEvent, Payload: payload,
	})
	if err != nil && postCtx.Err() == nil {
		h.mu.Lock()
		if h.state.Err == nil {
			h.state.Err = fmt.Errorf("post job finished %q: %w", summary.JobID, err)
		}
		h.mu.Unlock()
	}
}

// logTool prints a compact developer trace of agent tool activity (no command args).
func (h *Host) logTool(kind, id, name string) {
	line := fmt.Sprintf("agent type=%s id=%s", kind, id)
	if name != "" {
		line += " name=" + name
	}
	if h.options.Color {
		line = colorizeTool(kind, line)
	}
	_, _ = fmt.Fprintln(h.output, line)
	h.notify("tool", map[string]string{"type": kind, "id": id, "name": name})
}

func (h *Host) notify(topic string, payload any) {
	if h.options.Notify == nil {
		return
	}
	h.options.Notify(topic, payload)
}

func colorizeTool(kind, line string) string {
	const reset = "\033[0m"
	color := "\033[36m" // cyan default
	switch kind {
	case "bash":
		color = "\033[36m" // cyan
	case "jobs":
		color = "\033[35m" // magenta
	case "read_job":
		color = "\033[33m" // yellow
	case "send_to":
		color = "\033[32m" // green
	}
	return color + line + reset
}

func (h *Host) replyJSON(ctx context.Context, ref zeroloop.AgentRef, callID, eventID string, value any) error {
	h.mu.Lock()
	poster := h.poster
	h.mu.Unlock()
	if poster == nil {
		return fmt.Errorf("host poster is not configured")
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = poster.Post(ctx, ref, zeroloop.Event{
		ID: eventID, Kind: zeroloop.ToolResult, CallID: callID, Payload: payload,
	})
	return err
}

// Run keeps background jobs tied to the CLI lifetime. Poster must already be set.
func (h *Host) Run(ctx context.Context) {
	h.mu.Lock()
	h.rootCtx = ctx
	h.mu.Unlock()
	<-ctx.Done()
	h.mu.Lock()
	for _, rec := range h.byID {
		if rec.summary.Status != JobStopped && rec.cancel != nil {
			rec.cancel()
		}
	}
	h.mu.Unlock()
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func (h *Host) State() JobState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state
}

func (h *Host) ListJobs() []JobSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]JobSummary, 0, len(h.order))
	for _, id := range h.order {
		rec := h.byID[id]
		if rec == nil {
			continue
		}
		summary := rec.summary
		summary.StdoutLen = rec.stdout.Len()
		summary.StderrLen = rec.stderr.Len()
		summary.Truncated = rec.stdout.Truncated() || rec.stderr.Truncated()
		out = append(out, summary)
	}
	return out
}

func (h *Host) ReadJob(req JobReadRequest) (JobSnapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.byID[req.JobID]
	if rec == nil {
		return JobSnapshot{}, fmt.Errorf("unknown job_id %q", req.JobID)
	}
	stdout, stdoutTotal := rec.stdout.Slice(req.StdoutOffset, req.StdoutSize)
	stderr, stderrTotal := rec.stderr.Slice(req.StderrOffset, req.StderrSize)
	summary := rec.summary
	summary.StdoutLen = stdoutTotal
	summary.StderrLen = stderrTotal
	summary.Truncated = rec.stdout.Truncated() || rec.stderr.Truncated()
	return JobSnapshot{
		JobSummary:   summary,
		Stdout:       stdout,
		StdoutOffset: req.StdoutOffset,
		StdoutSize:   len(stdout),
		Stderr:       stderr,
		StderrOffset: req.StderrOffset,
		StderrSize:   len(stderr),
	}, nil
}

func newJobID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("job_%d", time.Now().UnixNano())
	}
	return "job_" + hex.EncodeToString(b[:])
}

type streamBuffer struct {
	mu        sync.Mutex
	data      []byte
	limit     int
	truncated bool
}

func newStreamBuffer(limit int) *streamBuffer {
	return &streamBuffer{limit: limit}
}

func (b *streamBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - len(b.data)
	if len(p) > remaining {
		b.truncated = true
	}
	if remaining > 0 {
		b.data = append(b.data, p[:min(len(p), remaining)]...)
	}
	return len(p), nil
}

func (b *streamBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.truncated
}

func (b *streamBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.data)
}

func (b *streamBuffer) Slice(offset, size int) (string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	total := len(b.data)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		return "", total
	}
	if size <= 0 {
		size = total - offset
	}
	end := offset + size
	if end > total {
		end = total
	}
	return string(b.data[offset:end]), total
}
