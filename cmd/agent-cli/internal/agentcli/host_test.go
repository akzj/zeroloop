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
	mu     sync.Mutex
	events []zeroloop.Event
}

func (m *memoryPoster) Post(_ context.Context, _ zeroloop.AgentRef, event zeroloop.Event) (zeroloop.EventSeq, error) {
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

func TestHostSendToUserAndPeer(t *testing.T) {
	var out bytes.Buffer
	host := agentcli.NewHost(fakeExecutor{started: make(chan struct{}, 1)}, &out, agentcli.HostOptions{})
	poster := &memoryPoster{}
	host.SetPoster(poster)
	host.SetResolveAgent(func(id string) (zeroloop.AgentRef, bool) {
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
