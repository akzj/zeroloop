package centerworker

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/akzj/zeroloop/protocol"
	"github.com/coder/websocket"
)

const MaxContextAgents = 64

type contextRequest struct {
	RequestID uint64               `json:"context_request_id"`
	Workspace protocol.WorkspaceID `json:"workspace_id"`
	Agents    []protocol.AgentID   `json:"agent_ids"`
}

type contextReply struct {
	RequestID uint64                  `json:"context_request_id"`
	Usage     []protocol.AgentContext `json:"usage"`
}

// ContextUsage reads a bounded batch over the authenticated Worker connection.
// Responses are independent of the durable inbox acknowledgements.
func (h *Hub) ContextUsage(ctx context.Context, worker string, workspace protocol.WorkspaceID, agents []protocol.AgentID) ([]protocol.AgentContext, error) {
	h.mu.Lock()
	s := h.sessions[worker]
	h.mu.Unlock()
	if s == nil {
		return nil, ErrNoWorker
	}
	if workspace == "" || len(agents) == 0 || len(agents) > MaxContextAgents {
		return nil, errors.New("invalid context request")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := h.Identity.Recheck(ctx, s.principal); err != nil {
		return nil, ErrNoWorker
	}
	s.contextMu.Lock()
	if len(s.contextPending) >= 16 {
		s.contextMu.Unlock()
		return nil, errors.New("worker context queries are busy")
	}
	s.contextID++
	id := s.contextID
	result := make(chan []protocol.AgentContext, 1)
	s.contextPending[id] = result
	s.contextMu.Unlock()
	defer func() {
		s.contextMu.Lock()
		delete(s.contextPending, id)
		s.contextMu.Unlock()
	}()

	raw, err := json.Marshal(contextRequest{RequestID: id, Workspace: workspace, Agents: agents})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Browser cancellation stops waiting for the reply without canceling the shared socket write.
	writeCtx, stopWrite := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	err = s.conn.Write(writeCtx, websocket.MessageText, raw)
	stopWrite()
	if err != nil {
		return nil, err
	}
	select {
	case usage := <-result:
		return usage, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.closed:
		return nil, ErrNoWorker
	}
}

func (s *session) receiveContext(reply contextReply) {
	s.contextMu.Lock()
	defer s.contextMu.Unlock()
	if result := s.contextPending[reply.RequestID]; result != nil {
		delete(s.contextPending, reply.RequestID)
		result <- reply.Usage
	}
}

func (c *Client) serveContext(ctx context.Context, conn *websocket.Conn, requests <-chan contextRequest) {
	for {
		select {
		case <-ctx.Done():
			return
		case query := <-requests:
			readCtx, cancel := context.WithTimeout(ctx, time.Second)
			var usage []protocol.AgentContext
			if c.InspectContext != nil {
				usage = c.InspectContext(readCtx, query.Workspace, query.Agents)
			}
			cancel()
			message, err := json.Marshal(contextReply{RequestID: query.RequestID, Usage: usage})
			if err == nil {
				writeCtx, cancel := context.WithTimeout(ctx, time.Second)
				_ = conn.Write(writeCtx, websocket.MessageText, message)
				cancel()
			}
		}
	}
}
