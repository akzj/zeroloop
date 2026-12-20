package agentcli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
)

type fakeExecutor struct {
	started chan struct{}
	delay   time.Duration
}

func (f fakeExecutor) Execute(ctx context.Context, req agentcli.BashRequest) agentcli.BashResult {
	waiter, err := f.Start(ctx, req, io.Discard, io.Discard)
	if err != nil {
		return agentcli.BashResult{Error: err.Error()}
	}
	return waiter.Wait()
}

func (f fakeExecutor) Start(ctx context.Context, req agentcli.BashRequest, stdout, stderr io.Writer) (agentcli.Waiter, error) {
	select {
	case f.started <- struct{}{}:
	default:
	}
	delay := f.delay
	if delay == 0 {
		delay = 30 * time.Millisecond
	}
	return delayWaiter{ctx: ctx, stdout: stdout, delay: delay}, nil
}

type delayWaiter struct {
	ctx    context.Context
	stdout io.Writer
	delay  time.Duration
}

func (d delayWaiter) Wait() agentcli.BashResult {
	_, _ = d.stdout.Write([]byte("hello-out"))
	select {
	case <-d.ctx.Done():
		return agentcli.BashResult{Error: d.ctx.Err().Error()}
	case <-time.After(d.delay):
		code := 0
		return agentcli.BashResult{Stdout: "hello-out", ExitCode: &code}
	}
}

type memoryPoster struct {
	mu             sync.Mutex
	events         []zeroloop.Event
	beforeExternal func()
}

func (m *memoryPoster) Post(_ context.Context, _ zeroloop.AgentRef, event zeroloop.Event) (zeroloop.EventSeq, error) {
	if event.Kind == zeroloop.ExternalEvent && m.beforeExternal != nil {
		m.beforeExternal()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, event)
	return zeroloop.EventSeq(len(m.events)), nil
}

func TestHostSyncCompletesWithinWait(t *testing.T) {
	started := make(chan struct{}, 1)
	host := agentcli.NewHost(fakeExecutor{started: started, delay: 20 * time.Millisecond}, io.Discard, agentcli.HostOptions{
		SyncWait: 200 * time.Millisecond,
	})
	poster := &memoryPoster{}
	host.SetPoster(poster)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		host.Run(ctx)
	}()

	ref := zeroloop.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	args, _ := json.Marshal(agentcli.BashRequest{Name: "read-file", Command: "printf hi"})
	if err := host.Handle(t.Context(), ref, zeroloop.Delivery{
		ID: "1",
		Message: zeroloop.Message{
			Kind: zeroloop.ToolCall, ToolName: agentcli.BashTool, CallID: "c1", Payload: args,
		},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("process did not start")
	}
	poster.mu.Lock()
	defer poster.mu.Unlock()
	if len(poster.events) != 1 || poster.events[0].Kind != zeroloop.ToolResult {
		t.Fatalf("events = %+v", poster.events)
	}
	var completed agentcli.BashCompleted
	if err := json.Unmarshal(poster.events[0].Payload, &completed); err != nil {
		t.Fatal(err)
	}
	if completed.DurationMS == nil || *completed.DurationMS < 0 || !completed.Sync || completed.Status != agentcli.JobStopped || completed.Stdout != "hello-out" {
		t.Fatalf("completed = %+v", completed)
	}
	if own := host.JobsFor(ref.WorkspaceID).ListJobs(); len(own) != 1 || own[0].WorkspaceID != ref.WorkspaceID {
		t.Fatalf("own workspace jobs = %+v", own)
	}
	other := host.JobsFor("other")
	if len(other.ListJobs()) != 0 {
		t.Fatal("foreign workspace listed another workspace's job")
	}
	if _, err := other.ReadJob(agentcli.JobReadRequest{JobID: completed.JobID}); err == nil {
		t.Fatal("foreign workspace read another workspace's job")
	}
	if host.State().Active != 0 {
		t.Fatalf("active = %d", host.State().Active)
	}
	cancel()
	<-done
}

func TestHostAsyncAfterSyncWait(t *testing.T) {
	started := make(chan struct{}, 1)
	host := agentcli.NewHost(fakeExecutor{started: started, delay: 150 * time.Millisecond}, io.Discard, agentcli.HostOptions{
		SyncWait: 40 * time.Millisecond,
	})
	posting, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	poster := &memoryPoster{beforeExternal: func() {
		close(posting)
		<-release
	}}
	host.SetPoster(poster)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		host.Run(ctx)
	}()

	ref := zeroloop.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	args, _ := json.Marshal(agentcli.BashRequest{Name: "slow", Command: "sleep"})
	if err := host.Handle(t.Context(), ref, zeroloop.Delivery{
		ID: "1",
		Message: zeroloop.Message{
			Kind: zeroloop.ToolCall, ToolName: agentcli.BashTool, CallID: "c1", Payload: args,
		},
	}); err != nil {
		t.Fatal(err)
	}
	poster.mu.Lock()
	if len(poster.events) != 1 || poster.events[0].Kind != zeroloop.ToolResult {
		poster.mu.Unlock()
		t.Fatalf("want async accept, got %+v", poster.events)
	}
	var accepted agentcli.JobAccepted
	if err := json.Unmarshal(poster.events[0].Payload, &accepted); err != nil {
		poster.mu.Unlock()
		t.Fatal(err)
	}
	poster.mu.Unlock()
	if !accepted.Async || accepted.Status != agentcli.JobRunning || accepted.JobID == "" {
		t.Fatalf("accepted = %+v", accepted)
	}

	select {
	case <-posting:
	case <-time.After(time.Second):
		t.Fatal("job completion was not posted")
	}
	peer := zeroloop.AgentRef{WorkspaceID: ref.WorkspaceID, AgentID: "peer"}
	if own, other := host.SessionJobs(ref).State(), host.SessionJobs(peer).State(); own.Active != 1 || other.Active != 0 {
		t.Fatalf("completion in flight should only hold the owner: own=%+v peer=%+v", own, other)
	}
	unblock()
	deadline := time.Now().Add(time.Second)
	for host.State().Active != 0 {
		if time.Now().After(deadline) {
			t.Fatal("job did not become inactive")
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, err := host.ReadJob(agentcli.JobReadRequest{JobID: accepted.JobID})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != agentcli.JobStopped || snap.Stdout != "hello-out" {
		t.Fatalf("stopped snapshot = %+v", snap)
	}
	poster.mu.Lock()
	defer poster.mu.Unlock()
	if len(poster.events) < 2 || poster.events[len(poster.events)-1].Kind != zeroloop.ExternalEvent {
		t.Fatalf("events = %+v", poster.events)
	}
	cancel()
	<-done
}

type blockingStartExecutor struct {
	fakeExecutor
	cancelled chan struct{}
	release   <-chan struct{}
}

func (f blockingStartExecutor) Start(ctx context.Context, _ agentcli.BashRequest, _, _ io.Writer) (agentcli.Waiter, error) {
	f.started <- struct{}{}
	<-ctx.Done()
	close(f.cancelled)
	<-f.release
	return nil, ctx.Err()
}

func TestHostShutdownWaitsForJobStartAndRejectsNewJobs(t *testing.T) {
	ctx, deadline := context.WithTimeout(t.Context(), 3*time.Second)
	defer deadline()
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	executor := blockingStartExecutor{
		fakeExecutor: fakeExecutor{started: make(chan struct{}, 1)},
		cancelled:    make(chan struct{}),
		release:      release,
	}
	host := agentcli.NewHost(executor, io.Discard, agentcli.HostOptions{})
	poster := &memoryPoster{}
	host.SetPoster(poster)
	lifetime, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		host.Run(lifetime)
	}()
	start := func(id string) error {
		return host.Handle(ctx, zeroloop.AgentRef{WorkspaceID: "ws", AgentID: "a"}, zeroloop.Delivery{
			Message: zeroloop.Message{
				Kind: zeroloop.ToolCall, ToolName: agentcli.BashTool, CallID: id,
				Payload: json.RawMessage(`{"name":"test","command":"noop"}`),
			},
		})
	}
	handled := make(chan error, 1)
	go func() { handled <- start("first") }()
	select {
	case <-executor.started:
	case <-ctx.Done():
		t.Fatal("job did not reach Start")
	}
	cancel()
	select {
	case <-executor.cancelled:
	case <-ctx.Done():
		t.Fatal("job was not cancelled")
	}
	select {
	case <-stopped:
		t.Fatal("host shut down before Start returned")
	case <-time.After(25 * time.Millisecond):
	}
	unblock()
	select {
	case err := <-handled:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("job handler did not return")
	}
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("host did not shut down")
	}
	if err := start("second"); err != nil {
		t.Fatal(err)
	}
	poster.mu.Lock()
	defer poster.mu.Unlock()
	if len(poster.events) != 2 || !strings.Contains(string(poster.events[1].Payload), "shutting down") {
		t.Fatalf("want shutdown result for new job, got %+v", poster.events)
	}
}

func TestHostSendToUserAndPeer(t *testing.T) {
	var out bytes.Buffer
	var activity, reply map[string]string
	host := agentcli.NewHost(fakeExecutor{started: make(chan struct{}, 1)}, &out, agentcli.HostOptions{
		Notify: func(topic string, payload any) {
			switch topic {
			case "tool":
				activity, _ = payload.(map[string]string)
			case "send_to":
				reply, _ = payload.(map[string]string)
			}
		},
	})
	poster := &memoryPoster{}
	host.SetPoster(poster)
	host.SetResolveAgent(func(workspace zeroloop.WorkspaceID, id string) (zeroloop.AgentRef, bool) {
		if id != "peer" {
			return zeroloop.AgentRef{}, false
		}
		return zeroloop.AgentRef{WorkspaceID: "ws", AgentID: "peer"}, true
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		host.Run(ctx)
	}()

	from := zeroloop.AgentRef{WorkspaceID: "ws", AgentID: "bash"}
	userArgs, _ := json.Marshal(agentcli.SendToRequest{To: agentcli.UserID, Text: "hello user"})
	if err := host.Handle(t.Context(), from, zeroloop.Delivery{
		ID: "d1", Message: zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: agentcli.SendToTool, CallID: "s1", Payload: userArgs},
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "hello user") {
		t.Fatalf("stdout = %q", out.String())
	}
	if activity["agent"] != "bash" || reply["from"] != "bash" || reply["to"] != agentcli.UserID {
		t.Fatalf("activity and reply must identify the emitting agent: %v, %v", activity, reply)
	}

	peerArgs, _ := json.Marshal(agentcli.SendToRequest{To: "peer", Text: "hello peer"})
	if err := host.Handle(t.Context(), from, zeroloop.Delivery{
		ID: "d2", Message: zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: agentcli.SendToTool, CallID: "s2", Payload: peerArgs},
	}); err != nil {
		t.Fatal(err)
	}
	poster.mu.Lock()
	defer poster.mu.Unlock()
	var found bool
	for _, ev := range poster.events {
		if ev.Kind != zeroloop.ExternalEvent {
			continue
		}
		if recv, ok := agentcli.ParseRecvFrom(ev.Payload); ok && recv.From == "bash" && recv.Text == "hello peer" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing peer recv_from in %+v", poster.events)
	}
	cancel()
	<-done
}
