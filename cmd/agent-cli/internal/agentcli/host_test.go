package agentcli_test

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
)

type fakeExecutor struct {
	started chan struct{}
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
	return delayWaiter{ctx: ctx, stdout: stdout}, nil
}

type delayWaiter struct {
	ctx    context.Context
	stdout io.Writer
}

func (d delayWaiter) Wait() agentcli.BashResult {
	_, _ = d.stdout.Write([]byte("hello-out"))
	select {
	case <-d.ctx.Done():
		return agentcli.BashResult{Error: d.ctx.Err().Error()}
	case <-time.After(30 * time.Millisecond):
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

func TestHostAcceptsNamedJobAndStreamsStatus(t *testing.T) {
	started := make(chan struct{}, 1)
	host := agentcli.NewHost(fakeExecutor{started: started}, io.Discard, agentcli.HostOptions{
		StartDelay: 40 * time.Millisecond,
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
	jobs := host.ListJobs()
	if len(jobs) != 1 || jobs[0].Status != agentcli.JobPending || jobs[0].Name != "read-file" {
		t.Fatalf("pending jobs = %+v", jobs)
	}
	select {
	case <-started:
		t.Fatal("process started before pending delay")
	case <-time.After(20 * time.Millisecond):
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("process did not start")
	}
	var snap agentcli.JobSnapshot
	deadline := time.Now().Add(time.Second)
	for {
		var err error
		snap, err = host.ReadJob(agentcli.JobReadRequest{JobID: jobs[0].JobID, StdoutOffset: 0, StdoutSize: 4})
		if err != nil {
			t.Fatal(err)
		}
		if snap.Status == agentcli.JobRunning || snap.Status == agentcli.JobStopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job never left pending: %+v", snap)
		}
		time.Sleep(5 * time.Millisecond)
	}
	deadline = time.Now().Add(time.Second)
	for host.State().Active != 0 {
		if time.Now().After(deadline) {
			t.Fatal("job did not become inactive")
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, err := host.ReadJob(agentcli.JobReadRequest{JobID: jobs[0].JobID})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != agentcli.JobStopped || snap.ExitCode == nil || *snap.ExitCode != 0 || snap.Stdout != "hello-out" {
		t.Fatalf("stopped snapshot = %+v", snap)
	}
	poster.mu.Lock()
	defer poster.mu.Unlock()
	if len(poster.events) < 2 || poster.events[0].Kind != zeroloop.ToolResult || poster.events[len(poster.events)-1].Kind != zeroloop.ExternalEvent {
		t.Fatalf("events = %+v", poster.events)
	}
	cancel()
	<-done
}
