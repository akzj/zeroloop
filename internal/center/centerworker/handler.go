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
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/pkg/rpc"
	"github.com/akzj/zeroloop/pkg/transport"
	"github.com/akzj/zeroloop/pkg/transport/websocket"
	"github.com/akzj/zeroloop/protocol"
)

var ErrNoWorker = errors.New("no worker attached")

type Hub struct {
	Profiles           bool
	State              func(context.Context, string, protocol.AgentStateChange)
	Preview            func(context.Context, string, centerprotocol.PreviewBlock) (int, error)
	Monitor            *centeridentity.Monitor
	Identity           *centeridentity.Authenticator
	Relay              func(context.Context, string)
	ConnectionsChanged func()
	mu                 sync.Mutex
	sessions           map[string]*session
}

type session struct {
	principal centeridentity.Principal
	conn      transport.Channel
	send      chan delivery
	closed    chan struct{}
	pending   *rpc.Pending[centerprotocol.WorkerContextReply]
}

type delivery struct {
	batch  []centerprotocol.InboxDelivery
	result chan deliveryResult
}

type deliveryResult struct {
	through uint64
	err     error
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != centerprotocol.WorkerPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	if h.Identity == nil || r.TLS == nil {
		http.Error(w, "node TLS required", http.StatusUnauthorized)
		return
	}
	principal, err := h.Identity.Verify(r.Context(), *r.TLS)
	if errors.Is(err, centeridentity.ErrUnavailable) {
		http.Error(w, "registry unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil || principal.Node().Role != centeridentity.Worker {
		http.Error(w, "node not admitted", http.StatusForbidden)
		return
	}
	conn, _, err := websocket.Accept(w, r, 192<<10, centerprotocol.WorkerProtocol(h.Profiles))
	if err != nil {
		return
	}
	defer conn.Close()
	id := principal.Node().ID
	s := &session{
		principal: principal, conn: conn, send: make(chan delivery), closed: make(chan struct{}),
		pending: rpc.NewPending[centerprotocol.WorkerContextReply](16),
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
	if h.ConnectionsChanged != nil {
		h.ConnectionsChanged()
	}
	defer func() {
		h.mu.Lock()
		delete(h.sessions, id)
		s.pending.Close()
		close(s.closed)
		h.mu.Unlock()
		if h.ConnectionsChanged != nil {
			h.ConnectionsChanged()
		}
	}()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if h.Relay != nil {
		go h.Relay(ctx, id)
	}
	var invalid <-chan struct{}
	var recheck <-chan time.Time
	if h.Monitor != nil {
		revoked, stop := h.Monitor.Watch(principal)
		defer stop()
		invalid = revoked
	} else {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		recheck = tick.C
	}
	receipts := make(chan receipt)
	// Do not hold up inbox ACKs or RPC replies behind a Store lookup.
	observations := make(chan centerprotocol.WorkerFrame, 64)
	go h.observe(ctx, id, conn, observations)
	go func() {
		defer close(receipts)
		for {
			data, err := conn.Receive(ctx)
			if err != nil {
				return
			}
			frame, err := centerprotocol.ParseWorker(data)
			if err != nil || h.Identity.Recheck(ctx, principal) != nil {
				return
			}
			switch {
			case frame.Kind == "response" && frame.Method == centerprotocol.ContextMethod:
				var reply centerprotocol.WorkerContextReply
				if len(data) > 64<<10 || json.Unmarshal(frame.Payload, &reply) != nil {
					return
				}
				s.pending.Resolve(frame.ID, reply)
			case frame.Kind == "response" && frame.Method == centerprotocol.InboxMethod:
				ack := receipt{id: frame.ID}
				if json.Unmarshal(frame.Payload, &ack.value) != nil {
					return
				}
				select {
				case receipts <- ack:
				case <-ctx.Done():
					return
				}
			case frame.Kind == "event" && frame.Method == centerprotocol.StateMethod && len(data) <= 2048,
				frame.Kind == "stream" && frame.Method == centerprotocol.PreviewMethod:
				select {
				case observations <- frame:
				default:
				}
			default:
				return
			}
		}
	}()
	var batchID uint64

	for {
		select {
		case <-ctx.Done():
			return
		case <-invalid:
			return
		case <-recheck:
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
			batchID++
			through, err := deliver(ctx, conn, receipts, batchID, req.batch)
			req.result <- deliveryResult{through: through, err: err}
			if err != nil {
				return
			}
		}
	}
}

type receipt struct {
	id    uint64
	value centerprotocol.WorkerReceipt
}

func deliver(ctx context.Context, conn transport.Channel, receipts <-chan receipt, id uint64, batch []centerprotocol.InboxDelivery) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := centerprotocol.SendWorker(ctx, conn, "request", centerprotocol.InboxMethod, id, batch); err != nil {
		return 0, err
	}
	select {
	case response, ok := <-receipts:
		ack := response.value
		first, last := batch[0], batch[len(batch)-1]
		if !ok || response.id != id || ack.WorkspaceID != first.WorkspaceID || ack.Through < first.WorkspaceSeq || ack.Through > last.WorkspaceSeq {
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
	if !centerprotocol.ValidInboxBatch(batch) {
		return 0, storeprotocol.ErrInvalid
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

func (h *Hub) observe(ctx context.Context, worker string, conn transport.Channel, frames <-chan centerprotocol.WorkerFrame) {
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-frames:
			switch f.Method {
			case centerprotocol.StateMethod:
				var update protocol.AgentStateChange
				if h.State != nil && json.Unmarshal(f.Payload, &update) == nil {
					h.State(ctx, worker, update)
				}
			case centerprotocol.PreviewMethod:
				var block centerprotocol.PreviewBlock
				if h.Preview == nil || json.Unmarshal(f.Payload, &block) != nil || !block.Valid() {
					continue
				}
				offset, err := h.Preview(ctx, worker, block)
				if err != nil {
					continue
				}
				write, stop := context.WithTimeout(ctx, time.Second)
				err = centerprotocol.SendWorker(write, conn, "response", centerprotocol.PreviewMethod, f.ID, offset)
				stop()
				if err != nil {
					return
				}
			}
		}
	}
}
