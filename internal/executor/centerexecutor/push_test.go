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
			ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{centerprotocol.ExecutorPushSubprotocol}})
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
				if json.Unmarshal(raw, &reply) != nil || reply.Type != want || want == "result" && (reply.Result == nil || reply.Result.ExitCode == nil || *reply.Result.ExitCode != 130) {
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
			offer := centerprotocol.ExecutorFrame{Type: "offer", JobID: "job", DispatchID: "dispatch", ContentRef: "content",
				Signed: json.RawMessage(`{"signed":true}`), Sealed: json.RawMessage(`{"sealed":true}`), StartBy: &startBy}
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
		Push: true, HTTP: server.Client(), BaseURL: server.URL,
		Recover: func(context.Context, func(Offer, int, string) error) error { return nil },
		Verify:  func(centertask.Payload, []byte) error { return nil },
		Launch: func(_ context.Context, offer Offer) (centertask.Payload, []byte, error) {
			if offer.Pushed == nil || string(offer.Pushed.Signed) != `{"signed":true}` || string(offer.Pushed.Sealed) != `{"sealed":true}` {
				return centertask.Payload{}, nil, errors.New("dispatch did not carry both objects")
			}
			return centertask.Payload{JobID: offer.JobID, ExpiresAt: offer.Pushed.StartBy}, nil, nil
		},
		Execute: func(ctx context.Context, offer Offer, _ centertask.Payload) (int, string, error) {
			close(executing)
			select {
			case <-offer.Pushed.Cancelled:
				return 130, "logs", nil
			case <-ctx.Done():
				return 0, "", ctx.Err()
			}
		},
	}
	_ = client.Run(ctx) // The server closes the socket after the result ACK.
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}
