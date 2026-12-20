package agentcli

import (
	"bytes"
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
	// WorkerMode permits registered remote tasks instead of local shell commands.
	WorkerMode bool
	// SyncWait is how long run_bash waits for completion before returning a
	// job_id. If the command finishes within SyncWait, the ToolResult is the
	// full stdout/stderr/exit payload (sync). Zero always returns job_id.
	SyncWait time.Duration
	// Color enables ANSI colors on developer tool traces when writing to a TTY.
	Color bool
	// Notify receives host-side observation events (tool traces, assistant text).
	Notify func(topic string, payload any)
	// ResolveAgent maps a workspace and agent ID to a mailbox ref for send_to. Optional until set.
	ResolveAgent func(workspace zeroloop.WorkspaceID, agentID string) (zeroloop.AgentRef, bool)
}

type Host struct {
	executor Executor
	output   io.Writer
	options  HostOptions

	mu              sync.Mutex
	poster          Poster
	rootCtx         context.Context
	jobsClosing     bool
	seen            map[callKey]bool
	order           []string
	byID            map[string]*jobRecord
	state           JobState
	workspaceStates map[zeroloop.WorkspaceID]JobState
	agentStates     map[zeroloop.AgentRef]JobState
	wg              sync.WaitGroup
}

type callKey struct {
	ref zeroloop.AgentRef
	id  string
}

type jobRecord struct {
	tool    string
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
func (h *Host) SetResolveAgent(fn func(workspace zeroloop.WorkspaceID, agentID string) (zeroloop.AgentRef, bool)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.options.ResolveAgent = fn
}

// Recover prepares a result for each interrupted call that does not already
// have a durable result. Call before starting the engine or any shell jobs.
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
			h.notify("assistant", map[string]string{"workspace_id": string(ref.WorkspaceID), "text": text})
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
		case BashTool, WorkerTaskTool:
			return h.startJob(ctx, ref, message)
		case ListJobsTool:
			h.logTool(ref, "jobs", message.CallID, "")
			return h.replyJSON(ctx, ref, message.CallID, "list-jobs:"+message.CallID, h.JobsFor(ref.WorkspaceID).ListJobs())
		case ReadJobTool:
			var req JobReadRequest
			if err := json.Unmarshal(message.Payload, &req); err != nil || req.JobID == "" {
				h.logTool(ref, "read_job", message.CallID, "")
				return h.replyJSON(ctx, ref, message.CallID, "read-job:"+message.CallID, map[string]string{
					"error": "read_job requires job_id",
				})
			}
			snap, err := h.JobsFor(ref.WorkspaceID).ReadJob(req)
			if err != nil {
				h.logTool(ref, "read_job", req.JobID, "")
				return h.replyJSON(ctx, ref, message.CallID, "read-job:"+message.CallID, map[string]string{
					"error": err.Error(),
				})
			}
			h.logTool(ref, "read_job", snap.JobID, snap.Name)
			return h.replyJSON(ctx, ref, message.CallID, "read-job:"+message.CallID, snap)
		case SendToTool:
			return h.sendTo(ctx, ref, message)
		default:
			h.logTool(ref, message.ToolName, message.CallID, "")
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
		h.logTool(from, "send_to", message.CallID, "")
		return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, map[string]string{
			"error": "send_to requires nonempty to and text",
		})
	}
	h.logTool(from, "send_to", message.CallID, req.To)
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
		h.notify("send_to", map[string]string{"workspace_id": string(from.WorkspaceID), "from": fromID, "to": UserID, "text": req.Text})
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
	target, ok := resolve(from.WorkspaceID, req.To)
	if !ok || target.WorkspaceID != from.WorkspaceID {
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
	h.notify("send_to", map[string]string{"workspace_id": string(from.WorkspaceID), "from": fromID, "to": req.To, "text": req.Text})
	return h.replyJSON(ctx, from, message.CallID, "send-to:"+message.CallID, SendToResult{To: req.To, Status: "delivered"})
}

func (h *Host) startJob(ctx context.Context, ref zeroloop.AgentRef, message zeroloop.Message) error {
	fail := func(text string) error {
		return h.replyJSON(ctx, ref, message.CallID, "bash-result:"+message.CallID, map[string]string{"error": text})
	}
	var request BashRequest
	if h.options.WorkerMode {
		if message.ToolName != WorkerTaskTool {
			return fail("local Bash is disabled in worker mode")
		}
		var task WorkerTaskRequest
		fields := json.NewDecoder(bytes.NewReader(message.Payload))
		fields.DisallowUnknownFields()
		if fields.Decode(&task) != nil || fields.Decode(new(any)) != io.EOF || task.Task == "" {
			return fail("run_task requires only a registered task id")
		}
		request = BashRequest{Name: task.Task, Command: task.Task}
	} else if message.ToolName != BashTool {
		return fail("remote worker is not configured")
	} else if json.Unmarshal(message.Payload, &request) != nil || request.Command == "" || request.Name == "" {
		return fail("run_bash requires nonempty name and command")
	}
	jobID := newJobID()
	now := time.Now().UTC()
	limit := 64 * 1024
	rec := &jobRecord{
		tool: message.ToolName,
		summary: JobSummary{
			WorkspaceID: ref.WorkspaceID,
			JobID:       jobID,
			Name:        request.Name,
			Status:      JobRunning,
			Command:     request.Command,
			CreatedAt:   now,
			StartedAt:   &now,
		},
		stdout: newStreamBuffer(limit),
		stderr: newStreamBuffer(limit),
		callID: message.CallID,
		agent:  ref,
	}
	h.mu.Lock()
	poster := h.poster
	if poster == nil {
		h.mu.Unlock()
		return fmt.Errorf("host poster is not configured")
	}
	if h.jobsClosing {
		h.mu.Unlock()
		return h.replyJSON(ctx, ref, message.CallID, "bash-result:"+message.CallID, map[string]string{
			"error": "job host is shutting down",
		})
	}
	jobCtx, cancel := context.WithCancel(h.rootCtx)
	rec.cancel = cancel

	h.byID[jobID] = rec
	h.order = append(h.order, jobID)
	h.changeJobState(ref, 1, nil)
	// Reserve before launching the process so Run cannot finish waiting
	// while Start or the handler's follow-up goroutines are still being set up.
	h.wg.Add(1)
	h.mu.Unlock()
	defer h.wg.Done()
	kind := "bash"
	if message.ToolName == WorkerTaskTool {
		kind = "task"
	}
	h.logTool(ref, kind, jobID, request.Name)

	waiter, err := h.executor.Start(jobCtx, request, rec.stdout, rec.stderr)
	if err != nil {
		cancel()
		h.finishRecord(jobID, BashResult{Error: err.Error()}, false)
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
		h.finishRecord(jobID, result, false)
		return h.replyJSON(ctx, ref, message.CallID, "bash-result:"+message.CallID, h.completedPayload(jobID, true))
	case <-timer.C:
		accepted := JobAccepted{
			JobID: jobID, Name: request.Name, Status: JobRunning, Command: request.Command, Async: true,
		}
		if err := h.replyJSON(ctx, ref, message.CallID, "bash-accept:"+message.CallID, accepted); err != nil {
			cancel()
			h.finishRecord(jobID, BashResult{Error: err.Error()}, false)
			return err
		}
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			result := <-done
			h.finishRecord(jobID, result, true)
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
	var tool string
	if rec.tool == WorkerTaskTool {
		tool = rec.tool
	}
	return BashCompleted{
		Tool:       tool,
		DurationMS: jobDurationMS(rec.summary),
		JobID:      jobID,
		Name:       rec.summary.Name,
		Status:     rec.summary.Status,
		ExitCode:   rec.summary.ExitCode,
		Error:      rec.summary.Error,
		Stdout:     stdout,
		Stderr:     stderr,
		Truncated:  rec.summary.Truncated,
		Sync:       sync,
	}
}

func (h *Host) finishRecord(jobID string, result BashResult, awaitingEvent bool) {
	finished := time.Now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.byID[jobID]
	if rec == nil || rec.summary.Status == JobStopped {
		return
	}
	rec.summary.Status = JobStopped
	rec.summary.FinishedAt = &finished
	rec.summary.ExitCode = result.ExitCode
	rec.summary.Error = result.Error
	rec.summary.Truncated = result.Truncated || rec.stdout.Truncated() || rec.stderr.Truncated()
	rec.summary.StdoutLen = rec.stdout.Len()
	rec.summary.StderrLen = rec.stderr.Len()
	if !awaitingEvent {
		h.changeJobState(rec.agent, -1, nil)
	}
}

// changeJobState requires the host lock.
func (h *Host) changeJobState(ref zeroloop.AgentRef, delta int, err error) {
	if h.workspaceStates == nil {
		h.workspaceStates = make(map[zeroloop.WorkspaceID]JobState)
	}
	if h.agentStates == nil {
		h.agentStates = make(map[zeroloop.AgentRef]JobState)
	}
	h.state = nextJobState(h.state, delta, err)
	h.workspaceStates[ref.WorkspaceID] = nextJobState(h.workspaceStates[ref.WorkspaceID], delta, err)
	h.agentStates[ref] = nextJobState(h.agentStates[ref], delta, err)
}

func nextJobState(state JobState, delta int, err error) JobState {
	state.Active += delta
	state.Revision++
	if state.Err == nil {
		state.Err = err
	}
	return state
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
	var jobErr error
	if err != nil && postCtx.Err() == nil {
		jobErr = fmt.Errorf("post job finished %q: %w", summary.JobID, err)
	}
	// Keep the job active for session completion until its event has been
	// posted, even though the shell process itself has already exited.
	h.mu.Lock()
	h.changeJobState(agent, -1, jobErr)
	h.mu.Unlock()
}

// logTool prints a compact developer trace of agent tool activity (no command args).
func (h *Host) logTool(ref zeroloop.AgentRef, kind, id, name string) {
	line := fmt.Sprintf("agent type=%s id=%s", kind, id)
	if name != "" {
		line += " name=" + name
	}
	if h.options.Color {
		line = colorizeTool(kind, line)
	}
	h.mu.Lock()
	_, _ = fmt.Fprintln(h.output, line)
	h.mu.Unlock()
	h.notify("tool", map[string]string{"workspace_id": string(ref.WorkspaceID), "agent": string(ref.AgentID), "type": kind, "id": id, "name": name})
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
	h.jobsClosing = true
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

type scopedJobs struct {
	host      *Host
	workspace zeroloop.WorkspaceID
	agent     zeroloop.AgentID
}

func (h *Host) JobsFor(workspace zeroloop.WorkspaceID) Jobs {
	return scopedJobs{host: h, workspace: workspace}
}

// SessionJobs lists workspace jobs but only tracks the target agent's jobs
// when deciding whether that agent's session has finished.
func (h *Host) SessionJobs(ref zeroloop.AgentRef) Jobs {
	return scopedJobs{host: h, workspace: ref.WorkspaceID, agent: ref.AgentID}
}

func (j scopedJobs) State() JobState {
	j.host.mu.Lock()
	defer j.host.mu.Unlock()
	if j.agent != "" {
		return j.host.agentStates[zeroloop.AgentRef{WorkspaceID: j.workspace, AgentID: j.agent}]
	}
	return j.host.workspaceStates[j.workspace]
}

func (j scopedJobs) ListJobs() []JobSummary { return j.host.listJobs(j.workspace) }
func (j scopedJobs) ReadJob(req JobReadRequest) (JobSnapshot, error) {
	return j.host.readJob(j.workspace, req)
}

func (h *Host) ListJobs() []JobSummary { return h.listJobs("") }

func (h *Host) listJobs(workspace zeroloop.WorkspaceID) []JobSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]JobSummary, 0, len(h.order))
	for _, id := range h.order {
		rec := h.byID[id]
		if rec == nil || (workspace != "" && rec.agent.WorkspaceID != workspace) {
			continue
		}
		summary := rec.summary
		summary.StdoutLen = rec.stdout.Len()
		summary.StderrLen = rec.stderr.Len()
		summary.Truncated = summary.Truncated || rec.stdout.Truncated() || rec.stderr.Truncated()
		out = append(out, summary)
	}
	return out
}

func (h *Host) ReadJob(req JobReadRequest) (JobSnapshot, error) { return h.readJob("", req) }

func (h *Host) readJob(workspace zeroloop.WorkspaceID, req JobReadRequest) (JobSnapshot, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.byID[req.JobID]
	if rec == nil || (workspace != "" && rec.agent.WorkspaceID != workspace) {
		return JobSnapshot{}, fmt.Errorf("unknown job_id %q", req.JobID)
	}
	stdout, stdoutTotal := rec.stdout.Slice(req.StdoutOffset, req.StdoutSize)
	stderr, stderrTotal := rec.stderr.Slice(req.StderrOffset, req.StderrSize)
	summary := rec.summary
	summary.StdoutLen = stdoutTotal
	summary.StderrLen = stderrTotal
	summary.Truncated = summary.Truncated || rec.stdout.Truncated() || rec.stderr.Truncated()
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
