package centerworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/retry"
	"github.com/akzj/zeroloop/pkg/rpc"
	"github.com/akzj/zeroloop/pkg/transport"
	"github.com/akzj/zeroloop/pkg/transport/websocket"
	"github.com/akzj/zeroloop/protocol"
)

type peer struct {
	conn    transport.Channel
	pending *rpc.Pending[int]
}

type Client struct {
	Profiles           bool
	active             atomic.Pointer[peer]
	HTTP               *http.Client
	BaseURL            string
	Post               func(context.Context, centerprotocol.InboxDelivery) error
	Control            func(context.Context, protocol.AgentRef, string) protocol.AgentSnapshot
	RequestCompact     func(context.Context, protocol.AgentRef) string
	InspectContext     func(context.Context, protocol.WorkspaceID, []protocol.AgentID) []protocol.AgentContext
	CertificateChanged func() <-chan struct{}
}

type transportError struct{ error }

func (e *transportError) Unwrap() error { return e.error }

// RunUntilStopped retains the Engine across network interruptions. Explicit
// denial, malformed frames and local delivery failures still end the session.
func (c *Client) RunUntilStopped(ctx context.Context) error {
	var b retry.Backoff
	for ctx.Err() == nil {
		start := time.Now()
		err := c.Run(ctx)
		var temporary *transportError
		if !errors.As(err, &temporary) {
			return err
		}
		if ctx.Err() != nil {
			break
		}
		if time.Since(start) >= 10*time.Second {
			b.Reset()
		}
		slog.Warn("worker.reconnecting")
		if b.Wait(ctx) != nil {
			break
		}
	}
	return ctx.Err()
}

func (c *Client) Run(ctx context.Context) (result error) {
	if c.HTTP == nil || c.BaseURL == "" || c.Post == nil {
		return errors.New("incomplete worker client")
	}
	var changed <-chan struct{}
	if c.CertificateChanged != nil {
		changed = c.CertificateChanged()
		c.HTTP.CloseIdleConnections()
	}
	conn, _, err := websocket.Dial(ctx, c.HTTP, c.BaseURL+centerprotocol.WorkerPath, (64<<10)*centerprotocol.MaxInboxBatch+1024, centerprotocol.WorkerProtocol(c.Profiles))
	if err != nil {
		if errors.Is(err, websocket.ErrProtocol) {
			return err
		}
		return &transportError{err}
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	current := &peer{conn: conn, pending: rpc.NewPending[int](64)}
	c.active.Store(current)
	defer func() { c.active.CompareAndSwap(current, nil); current.pending.Close() }()
	requests := make(chan queryRequest, 8)
	go c.serveContext(ctx, conn, requests)
	// Interrupt only the read. A batch already being persisted can still be acknowledged.
	readCtx, stopReading := context.WithCancel(ctx)
	defer stopReading()
	// Center waits for each receipt before dispatching the next batch. One
	// slot permits handoff while the previous Send returns. Never post from
	// two generations concurrently, even on disconnect or certificate change.
	inbox := make(chan inboxRequest, 1)
	finished := make(chan error, 1)
	go func() {
		defer stopReading()
		finished <- c.serveInbox(ctx, conn, inbox, changed)
	}()
	defer func() {
		cancel()
		if err := <-finished; err != nil {
			result = err
		}
	}()
	for {
		data, err := conn.Receive(readCtx)
		if err != nil {
			if errors.Is(err, websocket.ErrProtocol) {
				return err
			}
			return &transportError{err}
		}
		frame, err := centerprotocol.ParseWorker(data)
		if err != nil {
			return err
		}
		switch {
		case frame.Kind == "response" && frame.Method == centerprotocol.PreviewMethod:
			var offset int
			if json.Unmarshal(frame.Payload, &offset) != nil || offset < 0 || offset > centerprotocol.MaxPreviewBytes {
				return errors.New("invalid preview receipt")
			}
			current.pending.Resolve(frame.ID, offset)
			continue
		case frame.Kind == "request" && frame.Method == centerprotocol.ContextMethod:
			var query centerprotocol.WorkerContextRequest
			if json.Unmarshal(frame.Payload, &query) != nil || query.Workspace == "" || len(query.Agents) == 0 || len(query.Agents) > centerprotocol.MaxContextAgents {
				return errors.New("invalid worker context request")
			}
			select {
			case requests <- queryRequest{frame.ID, query}:
			default:
				write, stop := context.WithTimeout(ctx, time.Second)
				err := centerprotocol.SendWorker(write, conn, "response", centerprotocol.ContextMethod, frame.ID, centerprotocol.WorkerContextReply{Busy: true})
				stop()
				if err != nil {
					return &transportError{err}
				}
			}
			continue
		case frame.Kind == "request" && frame.Method == centerprotocol.InboxMethod:
		default:
			return errors.New("unexpected worker method")
		}
		var batch []centerprotocol.InboxDelivery
		if json.Unmarshal(frame.Payload, &batch) != nil || !centerprotocol.ValidInboxBatch(batch) {
			return errors.New("invalid worker inbox batch")
		}
		select {
		case inbox <- inboxRequest{frame.ID, batch}:
		default:
			return errors.New("unexpected pipelined inbox delivery")
		}
	}
}

type inboxRequest struct {
	id    uint64
	batch []centerprotocol.InboxDelivery
}

func (c *Client) serveInbox(ctx context.Context, conn transport.Channel, inbox <-chan inboxRequest, changed <-chan struct{}) error {
	for {
		var req inboxRequest
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			return nil
		case req = <-inbox:
		}
		if ctx.Err() != nil {
			return nil
		}
		batch := req.batch
		var err error
		ack := centerprotocol.WorkerReceipt{WorkspaceID: batch[0].WorkspaceID}
		// Bound the entire write pass instead of waiting for Agent execution.
		postCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		for _, msg := range batch {
			if err = c.Post(postCtx, msg); err != nil {
				break
			}
			ack.Through = msg.WorkspaceSeq
		}
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		if ack.Through != 0 {
			writeCtx, cancel := context.WithTimeout(ctx, time.Second)
			writeErr := centerprotocol.SendWorker(writeCtx, conn, "response", centerprotocol.InboxMethod, req.id, ack)
			cancel()
			if writeErr != nil {
				return &transportError{writeErr}
			}
		}
		if err != nil {
			return err
		}
	}
}

type queryRequest struct {
	id uint64
	centerprotocol.WorkerContextRequest
}

func (c *Client) serveContext(ctx context.Context, conn transport.Channel, requests <-chan queryRequest) {
	for {
		select {
		case <-ctx.Done():
			return
		case query := <-requests:
			readCtx, cancel := context.WithTimeout(ctx, time.Second)
			reply := centerprotocol.WorkerContextReply{}
			if query.Action != "" {
				if c.Control != nil && !query.Compact && (query.Action == "status" || len(query.Agents) == 1) {
					for _, id := range query.Agents {
						if readCtx.Err() != nil {
							break
						}
						reply.States = append(reply.States, c.Control(readCtx, protocol.AgentRef{WorkspaceID: query.Workspace, AgentID: id}, query.Action))
					}
				}
			} else if query.Compact {
				if len(query.Agents) == 1 && c.RequestCompact != nil {
					reply.CompactStatus = c.RequestCompact(readCtx, protocol.AgentRef{WorkspaceID: query.Workspace, AgentID: query.Agents[0]})
				}
			} else if c.InspectContext != nil {
				reply.Usage = c.InspectContext(readCtx, query.Workspace, query.Agents)
			}
			cancel()
			writeCtx, cancel := context.WithTimeout(ctx, time.Second)
			_ = centerprotocol.SendWorker(writeCtx, conn, "response", centerprotocol.ContextMethod, query.id, reply)
			cancel()
		}
	}
}

func (c *Client) PublishState(ctx context.Context, state protocol.AgentStateChange) error {
	peer := c.active.Load()
	if peer == nil {
		return rpc.ErrClosed
	}
	return centerprotocol.SendWorker(ctx, peer.conn, "event", centerprotocol.StateMethod, 0, state)
}

func (c *Client) SendPreview(ctx context.Context, block centerprotocol.PreviewBlock) (int, error) {
	peer := c.active.Load()
	if peer == nil {
		return 0, rpc.ErrClosed
	}
	return peer.pending.Call(ctx, func(id uint64) error {
		write, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		return centerprotocol.SendWorker(write, peer.conn, "stream", centerprotocol.PreviewMethod, id, block)
	})
}
