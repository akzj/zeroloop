package centerworker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	cp "github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/transport"
	"github.com/akzj/zeroloop/pkg/transport/websocket"
	"github.com/akzj/zeroloop/protocol"
)

type testPeer struct {
	t   *testing.T
	ctx context.Context
	transport.Channel
}

func connectWorker(t *testing.T, c *Client) testPeer {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	ready := make(chan transport.Channel, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch, _, err := websocket.Accept(w, r, 65536, cp.WorkerSubprotocol)
		if err != nil {
			t.Error(err)
			return
		}
		ready <- ch
		<-ctx.Done()
		ch.Close()
	}))
	c.BaseURL = srv.URL
	c.HTTP = srv.Client()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	t.Cleanup(func() { cancel(); srv.Close(); <-done })
	select {
	case ch := <-ready:
		return testPeer{t, ctx, ch}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	panic("unreachable")
}
func (p testPeer) send(method string, id uint64, v any) {
	p.t.Helper()
	if err := cp.SendWorker(p.ctx, p.Channel, "request", method, id, v); err != nil {
		p.t.Fatal(err)
	}
}
func (p testPeer) next(method string) cp.WorkerFrame {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.ctx, time.Second)
	defer cancel()
	b, err := p.Receive(ctx)
	if err != nil {
		p.t.Fatal(method, err)
	}
	f, err := cp.ParseWorker(b)
	if err != nil || f.Method != method {
		p.t.Fatal(f, err)
	}
	return f
}
func (p testPeer) wait(started <-chan struct{}) {
	p.t.Helper()
	select {
	case <-started:
	case <-p.ctx.Done():
		p.t.Fatal(p.ctx.Err())
	}
}
func controlRequest(action string) cp.WorkerContextRequest {
	return cp.WorkerContextRequest{Workspace: "ws", Agents: []protocol.AgentID{"a"}, Action: action}
}
func TestSlowInboxAllowsControlAndPreview(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	c := &Client{Post: func(ctx context.Context, _ cp.InboxDelivery) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, Control: func(_ context.Context, ref protocol.AgentRef, _ string) protocol.AgentSnapshot {
		return protocol.AgentSnapshot{AgentStateChange: protocol.AgentStateChange{AgentRef: ref, State: protocol.AgentStopped}}
	}}
	p := connectWorker(t, c)
	ref := cp.ChatRef{WorkspaceID: "ws", AgentID: "a"}
	p.send(cp.InboxMethod, 1, []cp.InboxDelivery{{ChatRef: ref, Event: protocol.Event{ID: "one", WorkspaceSeq: 1, AgentSeq: 1}}})
	p.wait(started)
	p.send(cp.ContextMethod, 2, controlRequest("stop"))
	f := p.next(cp.ContextMethod)
	var reply cp.WorkerContextReply
	if json.Unmarshal(f.Payload, &reply) != nil || f.ID != 2 || len(reply.States) != 1 || reply.States[0].State != protocol.AgentStopped {
		t.Fatal(string(f.Payload))
	}
	result := make(chan int, 1)
	go func() {
		ctx, cancel := context.WithTimeout(p.ctx, time.Second)
		defer cancel()
		n, _ := c.SendPreview(ctx, cp.PreviewBlock{ChatRef: ref, PreviewCursor: cp.PreviewCursor{Attempt: "a"}, Sealed: make([]byte, 31)})
		result <- n
	}()
	f = p.next(cp.PreviewMethod)
	if err := cp.SendWorker(p.ctx, p.Channel, "response", cp.PreviewMethod, f.ID, 3); err != nil {
		t.Fatal(err)
	}
	if <-result != 3 {
		t.Fatal("preview receipt blocked")
	}
	close(release)
	f = p.next(cp.InboxMethod)
	var ack cp.WorkerReceipt
	if json.Unmarshal(f.Payload, &ack) != nil || ack.Through != 1 || f.ID != 1 {
		t.Fatal(f)
	}
}
func TestControlQueueBusy(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	first := true
	c := &Client{Post: func(context.Context, cp.InboxDelivery) error { return nil }, Control: func(ctx context.Context, _ protocol.AgentRef, action string) protocol.AgentSnapshot {
		if action == "stop" {
			t.Error("rejected command ran")
		}
		if first {
			first = false
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return protocol.AgentSnapshot{}
	}}
	p := connectWorker(t, c)
	p.send(cp.ContextMethod, 1, controlRequest("status"))
	p.wait(started)
	for i := uint64(2); i <= 9; i++ {
		p.send(cp.ContextMethod, i, controlRequest("status"))
	}
	p.send(cp.ContextMethod, 10, controlRequest("stop"))
	f := p.next(cp.ContextMethod)
	var r struct{ Busy bool }
	if json.Unmarshal(f.Payload, &r) != nil || !r.Busy || f.ID != 10 {
		t.Fatalf("expected busy, got %d %s", f.ID, f.Payload)
	}
	close(release)
	for i := uint64(1); i <= 9; i++ {
		if f := p.next(cp.ContextMethod); f.ID != i {
			t.Fatal(f.ID)
		}
	}
}

func TestInboxOnlyAcknowledgesStoredPrefix(t *testing.T) {
	c := &Client{Post: func(_ context.Context, msg cp.InboxDelivery) error {
		if msg.WorkspaceSeq == 2 {
			return context.DeadlineExceeded
		}
		if msg.WorkspaceSeq > 2 {
			t.Error("posted past failure")
		}
		return nil
	}}
	p := connectWorker(t, c)
	var batch []cp.InboxDelivery
	for i := uint64(1); i <= 3; i++ {
		batch = append(batch, cp.InboxDelivery{ChatRef: cp.ChatRef{WorkspaceID: "ws", AgentID: "a"}, Event: protocol.Event{ID: string(rune('a' + i)), WorkspaceSeq: i, AgentSeq: i}})
	}
	p.send(cp.InboxMethod, 42, batch)
	f := p.next(cp.InboxMethod)
	var ack cp.WorkerReceipt
	if json.Unmarshal(f.Payload, &ack) != nil || f.ID != 42 || ack.Through != 1 || ack.WorkspaceID != "ws" {
		t.Fatal(f)
	}
	if _, err := p.Receive(p.ctx); err == nil || p.ctx.Err() != nil {
		t.Fatal("session did not close on local delivery failure")
	}
}

func TestDisconnectCancelsInbox(t *testing.T) {
	started, exited := make(chan struct{}), make(chan struct{})
	c := &Client{Post: func(ctx context.Context, _ cp.InboxDelivery) error {
		close(started)
		<-ctx.Done()
		close(exited)
		return ctx.Err()
	}}
	p := connectWorker(t, c)
	p.send(cp.InboxMethod, 1, []cp.InboxDelivery{{ChatRef: cp.ChatRef{WorkspaceID: "ws", AgentID: "a"}, Event: protocol.Event{ID: "one", WorkspaceSeq: 1, AgentSeq: 1}}})
	p.wait(started)
	p.Close()
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("inbox writer survived disconnect")
	}
}
