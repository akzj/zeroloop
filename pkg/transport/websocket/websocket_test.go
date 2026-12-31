package websocket_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	cp "github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/transporttest"
	"github.com/akzj/zeroloop/pkg/transport"
	ws "github.com/akzj/zeroloop/pkg/transport/websocket"
)

func dial(t *testing.T, server, client string) (transport.Channel, transport.Channel, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	peer := make(chan transport.Channel, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch, _, err := ws.Accept(w, r, 1<<20, server)
		if err == nil {
			peer <- ch
		}
	}))
	t.Cleanup(srv.Close)
	ch, _, err := ws.Dial(ctx, srv.Client(), srv.URL, 1<<20, client)
	if err != nil {
		return nil, nil, err
	}
	select {
	case other := <-peer:
		return ch, other, nil
	case <-ctx.Done():
		ch.Close()
		return nil, nil, ctx.Err()
	}
}
func TestWebSocketContract(t *testing.T) {
	transporttest.Contract(t, func(t *testing.T) (transport.Channel, transport.Channel) {
		a, b, err := dial(t, cp.WorkerSubprotocol, cp.WorkerSubprotocol)
		if err != nil {
			t.Fatal(err)
		}
		return a, b
	})
}
func TestWorkerUpgrade(t *testing.T) {
	const old = "zeroloop.worker.v4"
	for _, server := range []string{old, cp.WorkerSubprotocol, cp.WorkerProtocol(true)} {
		for _, client := range []string{old, cp.WorkerSubprotocol, cp.WorkerProtocol(true)} {
			t.Run(server+"/"+client, func(t *testing.T) {
				a, b, err := dial(t, server, client)
				if a != nil {
					defer a.Close()
					defer b.Close()
				}
				if server == client {
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(err, ws.ErrProtocol) {
					t.Fatalf("mismatched handshake: %v", err)
				}
			})
		}
	}
}
