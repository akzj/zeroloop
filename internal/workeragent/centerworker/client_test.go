package centerworker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/rpc"
	"github.com/akzj/zeroloop/pkg/transport/websocket"
)

func TestPreviewDisconnectReleasesWaiterWithoutReplay(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	var connections atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ch, _, err := websocket.Accept(w, r, 4096, centerprotocol.WorkerSubprotocol)
		if err != nil {
			t.Error(err)
			return
		}
		defer ch.Close()
		generation := connections.Add(1)
		raw, err := ch.Receive(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		f, err := centerprotocol.ParseWorker(raw)
		var p centerprotocol.PreviewBlock
		if err != nil || f.Kind != "stream" || f.Method != centerprotocol.PreviewMethod || json.Unmarshal(f.Payload, &p) != nil || !p.Valid() {
			t.Error("invalid preview")
			return
		}
		if generation == 1 {
			if p.Size() != 3 {
				t.Error("expected first block")
			}
			return // Lose the ACK after accepting the first block.
		}
		if p.Size() != 0 {
			t.Error("transport replayed application data")
		}
		if err := centerprotocol.SendWorker(ctx, ch, "response", f.Method, f.ID, 3); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
	}))
	defer server.Close()
	defer stop()
	client := &Client{BaseURL: server.URL, HTTP: server.Client(), Post: func(context.Context, centerprotocol.InboxDelivery) error { return nil }}
	done := make(chan error, 1)
	start := func() {
		go func() { done <- client.Run(ctx) }()
		for client.active.Load() == nil {
			select {
			case e := <-done:
				t.Fatal(e)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
	}
	start()
	block := centerprotocol.PreviewBlock{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}, PreviewCursor: centerprotocol.PreviewCursor{Attempt: "attempt"}, Sealed: make([]byte, 31)}
	if _, err := client.SendPreview(ctx, block); !errors.Is(err, rpc.ErrClosed) {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("missing disconnect")
	}
	if _, err := client.SendPreview(ctx, block); !errors.Is(err, rpc.ErrClosed) {
		t.Fatal(err)
	}
	start()
	block.Sealed = nil
	if n, err := client.SendPreview(ctx, block); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	stop()
	<-done
}
