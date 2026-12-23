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
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/protocol"
	"github.com/coder/websocket"
)

const Subprotocol = "zeroloop.worker.v4"
const Path = "/v1/worker"

var ErrNoWorker = errors.New("no worker attached")

type Hub struct {
	Identity *centeridentity.Authenticator
	Relay    func(context.Context, string)
	mu       sync.Mutex
	sessions map[string]*session
}
type session struct {
	principal centeridentity.Principal
	conn      *websocket.Conn
	send      chan delivery
	closed    chan struct{}

	contextMu      sync.Mutex
	contextID      uint64
	contextPending map[uint64]chan []protocol.AgentContext
}
type delivery struct {
	batch  []centerprotocol.InboxDelivery
	result chan deliveryResult
}
type deliveryResult struct {
	through uint64
	err     error
}

type receipt struct {
	WorkspaceID string `json:"workspace_id"`
	Through     uint64 `json:"through_seq"`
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
	conn.SetReadLimit(64 << 10)
	id := principal.Node().ID
	s := &session{
		principal: principal, conn: conn, send: make(chan delivery), closed: make(chan struct{}),
		contextPending: make(map[uint64]chan []protocol.AgentContext),
	}
	h.mu.Lock()
	if h.sessions[id] != nil {
		h.mu.Unlock()
		return
	}
	if h.sessions == nil {
		h.sessions = make(map[string]*session)
	}
	h.sessions[id] = s
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.sessions, id)
		close(s.closed)
		h.mu.Unlock()
	}()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if h.Relay != nil {
		go h.Relay(ctx, id)
	}
	recheck := time.NewTicker(time.Second)
	defer recheck.Stop()
	receipts := make(chan receipt)
	go func() {
		defer close(receipts)
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil || kind != websocket.MessageText {
				return
			}
			var frame struct {
				receipt
				contextReply
			}
			if json.Unmarshal(data, &frame) != nil {
				return
			}
			if err := h.Identity.Recheck(ctx, principal); err != nil {
				return
			}
			if frame.RequestID != 0 {
				s.receiveContext(frame.contextReply)
				continue
			}
			if frame.WorkspaceID == "" {
				return
			}
			select {
			case receipts <- frame.receipt:
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-recheck.C:
			if err := h.Identity.Recheck(ctx, principal); err != nil {
				return
			}
		case <-receipts:
			return
		case req := <-s.send:
			if err := h.Identity.Recheck(ctx, principal); err != nil {
				req.result <- deliveryResult{err: err}
				return
			}
			through, err := deliver(ctx, conn, receipts, req.batch)
			req.result <- deliveryResult{through: through, err: err}
			if err != nil {
				return
			}
		}
	}
}

func validBatch(batch []centerprotocol.InboxDelivery) bool {
	if len(batch) == 0 || len(batch) > centerprotocol.MaxInboxBatch {
		return false
	}
	first := batch[0]
	for i, message := range batch {
		if message.WorkspaceID == "" || message.WorkspaceID != first.WorkspaceID ||
			message.AgentID == "" || message.Event.ID == "" || message.AgentSeq == 0 ||
			message.WorkspaceSeq == 0 || message.WorkspaceSeq != first.WorkspaceSeq+uint64(i) {
			return false
		}
	}
	return true
}

func deliver(ctx context.Context, conn *websocket.Conn, receipts <-chan receipt, batch []centerprotocol.InboxDelivery) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	data, err := json.Marshal(batch)
	if err != nil {
		return 0, err
	}
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		return 0, err
	}
	select {
	case ack, ok := <-receipts:
		first, last := batch[0], batch[len(batch)-1]
		if !ok || ack.WorkspaceID != first.WorkspaceID || ack.Through < first.WorkspaceSeq || ack.Through > last.WorkspaceSeq {
			return 0, errors.New("worker inbox did not acknowledge delivery")
		}
		return ack.Through, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (h *Hub) Connected(worker string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[worker] != nil
}

// Deliver waits only for the Worker to confirm a durable prefix of the batch.
func (h *Hub) Deliver(ctx context.Context, worker string, batch []centerprotocol.InboxDelivery) (uint64, error) {
	if !validBatch(batch) {
		return 0, centerstore.ErrInvalid
	}
	h.mu.Lock()
	s := h.sessions[worker]
	h.mu.Unlock()
	if s == nil {
		return 0, ErrNoWorker
	}
	req := delivery{batch: batch, result: make(chan deliveryResult, 1)}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-s.closed:
		return 0, ErrNoWorker
	case s.send <- req:
	}
	select {
	case result := <-req.result:
		return result.through, result.err
	case <-s.closed:
	case <-ctx.Done():
	}
	select {
	case result := <-req.result:
		return result.through, result.err
	default:
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return 0, ErrNoWorker
	}
}
