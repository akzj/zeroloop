package centerexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/coder/websocket"
)

func TestPushedJobStartsWithoutAcknowledgmentAndReceivesCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	executing := make(chan struct{})
	serverDone := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serverDone <- func() error {
			if r.URL.Path != centerprotocol.ExecutorPath {
				return errors.New("unexpected HTTPS data request")
			}
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{centerprotocol.ExecutorSubprotocol}})
			if err != nil {
				return err
			}
			defer ws.CloseNow()
			read := func(want string) error {
				_, raw, err := ws.Read(ctx)
				if err != nil {
					return err
				}
				var reply centerprotocol.ExecutorReply
				if json.Unmarshal(raw, &reply) != nil || reply.Type != want || want == "result" && (reply.Result == nil || !reply.Result.Cancelled || reply.Result.ExitCode == nil || *reply.Result.ExitCode != 130) {
					return errors.New("unexpected executor reply: " + string(raw))
				}
				return nil
			}
			write := func(frame centerprotocol.ExecutorFrame) error {
				raw, err := json.Marshal(frame)
				if err != nil {
					return err
				}
				return ws.Write(ctx, websocket.MessageText, raw)
			}
			if err := read("ready"); err != nil {
				return err
			}
			startBy := time.Now().Add(centerprotocol.ExecutorStartWindow)
			signed, err := centertask.MarshalEnvelope(centertask.NewEnvelope(centertask.Payload{
				JobID: "job", WorkerID: "worker", TargetID: "executor", Purpose: "content",
				Permission: "content", Version: centertask.VersionShellV1, ExpiresAt: startBy,
			}, []byte("test signature")))
			if err != nil {
				return err
			}
			offer := centerprotocol.ExecutorFrame{Type: "offer", JobID: "job", DispatchID: "dispatch", ContentRef: "content",
				Signed: signed, Sealed: json.RawMessage(`{"sealed":true}`), StartBy: &startBy}
			if err := write(offer); err != nil {
				return err
			}
			if err := read("received"); err != nil {
				return err
			}
			select {
			case <-executing:
			case <-ctx.Done():
				return errors.New("executor waited for permission after receiving pushed job")
			}
			if err := write(centerprotocol.ExecutorFrame{Type: "cancel", JobID: "job", DispatchID: "dispatch"}); err != nil {
				return err
			}
			if err := read("result"); err != nil {
				return err
			}
			return write(centerprotocol.ExecutorFrame{Type: "result_ack", JobID: "job", DispatchID: "dispatch"})
		}()
	}))
	defer server.Close()
	client := &Client{
		Dial:    WebSocketDialer(server.Client(), server.URL),
		Recover: func(context.Context, func(Offer, centerprotocol.Result) error) error { return nil },
		Verify:  func(centertask.Payload, []byte) error { return nil },
		Execute: func(ctx context.Context, offer Offer, _ centertask.Payload) (centerprotocol.Result, error) {
			if string(offer.Sealed) != `{"sealed":true}` {
				return centerprotocol.Result{}, errors.New("missing sealed input")
			}
			close(executing)
			select {
			case <-offer.Cancelled:
				return centerprotocol.Result{ExitCode: 130, LogsRef: "logs", Cancelled: true}, nil
			case <-ctx.Done():
				return centerprotocol.Result{}, ctx.Err()
			}
		},
	}
	changed := make(chan struct{})
	close(changed)
	_ = client.RunWithDrain(ctx, changed) // The legacy peer never receives drain.
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func TestExecutorCapacityNegotiation(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		slots    int
		drain    bool
	}{
		{"zeroloop.executor.parallel.v3", 16, true},
		{"zeroloop.executor.parallel.v2", 8, true},
		{"zeroloop.executor.parallel.v1", 4, true},
		{"zeroloop.executor.drain.v1", 1, true},
		{"zeroloop.executor", 1, false},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{tc.protocol}})
				if err != nil {
					t.Error(err)
					return
				}
				defer ws.CloseNow()
				_, _, _ = ws.Read(r.Context())
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ch, drain, err := WebSocketDialer(srv.Client(), srv.URL)(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ch.Close()
			slots := 1
			if parallel, ok := ch.(parallelChannel); ok {
				slots = parallel.slots
			}
			if slots != tc.slots || drain != tc.drain {
				t.Fatalf("slots=%d drain=%v", slots, drain)
			}
		})
	}
}
