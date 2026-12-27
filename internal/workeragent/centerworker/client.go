package centerworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/retry"
	"github.com/akzj/zeroloop/protocol"
	"github.com/coder/websocket"
)

type Client struct {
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

func (c *Client) Run(ctx context.Context) error {
	if c.HTTP == nil || c.BaseURL == "" || c.Post == nil {
		return errors.New("incomplete worker client")
	}
	var changed <-chan struct{}
	if c.CertificateChanged != nil {
		changed = c.CertificateChanged()
		c.HTTP.CloseIdleConnections()
	}
	conn, response, err := websocket.Dial(ctx, c.BaseURL+centerprotocol.WorkerPath, &websocket.DialOptions{
		HTTPClient: c.HTTP, Subprotocols: []string{centerprotocol.WorkerSubprotocol},
	})
	if err != nil {
		if response != nil && response.StatusCode >= 400 && response.StatusCode < 500 {
			return err
		}
		return &transportError{err}
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if conn.Subprotocol() != centerprotocol.WorkerSubprotocol {
		return errors.New("invalid worker protocol")
	}
	conn.SetReadLimit((64 << 10) * centerprotocol.MaxInboxBatch)
	requests := make(chan centerprotocol.WorkerContextRequest, 8)
	go c.serveContext(ctx, conn, requests)
	// Interrupt only the read. A batch already being persisted can still be acknowledged.
	readCtx, stopReading := context.WithCancel(ctx)
	defer stopReading()
	if changed != nil {
		go func() {
			select {
			case <-changed:
				stopReading()
			case <-ctx.Done():
			}
		}()
	}
	for {
		kind, data, err := conn.Read(readCtx)
		if err != nil {
			return &transportError{err}
		}
		data = bytes.TrimSpace(data)
		if kind != websocket.MessageText || len(data) == 0 {
			return errors.New("invalid worker frame")
		}
		if data[0] == '{' {
			var query centerprotocol.WorkerContextRequest
			if json.Unmarshal(data, &query) != nil || query.RequestID == 0 || query.Workspace == "" || len(query.Agents) == 0 || len(query.Agents) > centerprotocol.MaxContextAgents {
				return errors.New("invalid worker context request")
			}
			select {
			case requests <- query:
			default:
			}
			continue
		}
		var batch []centerprotocol.InboxDelivery
		if json.Unmarshal(data, &batch) != nil || !centerprotocol.ValidInboxBatch(batch) {
			return errors.New("invalid worker inbox batch")
		}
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
		if ack.Through != 0 {
			raw, _ := json.Marshal(ack)
			writeCtx, cancel := context.WithTimeout(ctx, time.Second)
			writeErr := conn.Write(writeCtx, websocket.MessageText, raw)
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

func (c *Client) serveContext(ctx context.Context, conn *websocket.Conn, requests <-chan centerprotocol.WorkerContextRequest) {
	for {
		select {
		case <-ctx.Done():
			return
		case query := <-requests:
			readCtx, cancel := context.WithTimeout(ctx, time.Second)
			reply := centerprotocol.WorkerContextReply{RequestID: query.RequestID}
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
			message, err := json.Marshal(reply)
			if err == nil {
				writeCtx, cancel := context.WithTimeout(ctx, time.Second)
				_ = conn.Write(writeCtx, websocket.MessageText, message)
				cancel()
			}
		}
	}
}
