// Package centerworker transports durable inbox deliveries to a Worker.
package centerworker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/coder/websocket"
)

const Subprotocol = "zeroloop.worker.v2"
const Path = "/v1/worker"

var ErrNoWorker = errors.New("no worker attached")

type Hub struct {
	Identity *centeridentity.Authenticator
	mu       sync.Mutex
	session  *session
}
type session struct {
	id     string
	send   chan delivery
	closed chan struct{}
}
type delivery struct {
	msg    centerstore.InboxDelivery
	result chan error
}
type receipt struct {
	ID     string `json:"id"`
	Stored bool   `json:"stored"`
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != Path || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	if h.Identity == nil || r.TLS == nil {
		http.Error(w, "node TLS required", http.StatusUnauthorized)
		return
	}
	principal, err := h.Identity.Verify(r.Context(), *r.TLS)
	if err != nil || principal.Node().Role != centeridentity.Worker {
		http.Error(w, "node not admitted", http.StatusForbidden)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Subprotocol}})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	if conn.Subprotocol() != Subprotocol {
		return
	}
	conn.SetReadLimit(4096)
	s := &session{id: principal.Node().ID, send: make(chan delivery), closed: make(chan struct{})}
	h.mu.Lock()
	if h.session != nil {
		h.mu.Unlock()
		return
	}
	h.session = s
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.session = nil
		close(s.closed)
		h.mu.Unlock()
	}()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	receipts := make(chan receipt)
	go func() {
		defer close(receipts)
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil || kind != websocket.MessageText {
				return
			}
			var ack receipt
			if json.Unmarshal(data, &ack) != nil || ack.ID == "" {
				return
			}
			select {
			case receipts <- ack:
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-receipts:
			return
		case req := <-s.send:
			if err := h.Identity.Recheck(ctx, principal); err != nil {
				req.result <- err
				return
			}
			if err := deliver(ctx, conn, receipts, req.msg); err != nil {
				req.result <- err
				return
			}
			req.result <- nil
		}
	}
}

func deliver(ctx context.Context, conn *websocket.Conn, receipts <-chan receipt, msg centerstore.InboxDelivery) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		return err
	}
	select {
	case ack, ok := <-receipts:
		if !ok || ack.ID != msg.Event.ID || !ack.Stored {
			return errors.New("worker inbox did not acknowledge delivery")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *Hub) Worker() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.session == nil {
		return ""
	}
	return h.session.id
}

// Deliver waits for a mailbox write receipt. Agent execution has its own lifetime.
func (h *Hub) Deliver(ctx context.Context, worker string, msg centerstore.InboxDelivery) error {
	h.mu.Lock()
	s := h.session
	h.mu.Unlock()
	if s == nil || s.id != worker {
		return ErrNoWorker
	}
	req := delivery{msg: msg, result: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closed:
		return ErrNoWorker
	case s.send <- req:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closed:
		return ErrNoWorker
	case err := <-req.result:
		return err
	}
}
