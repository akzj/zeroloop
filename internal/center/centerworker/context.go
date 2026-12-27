package centerworker

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/protocol"
	"github.com/coder/websocket"
)

// ContextUsage reads a bounded batch over the authenticated Worker connection.
// Responses are independent of the durable inbox acknowledgements.
func (h *Hub) ContextUsage(ctx context.Context, worker string, workspace protocol.WorkspaceID, agents []protocol.AgentID) ([]protocol.AgentContext, error) {
	reply, err := h.contextRequest(ctx, worker, workspace, agents, false, "")
	return reply.Usage, err
}

func (h *Hub) RequestCompact(ctx context.Context, worker string, ref protocol.AgentRef) (string, error) {
	reply, err := h.contextRequest(ctx, worker, ref.WorkspaceID, []protocol.AgentID{ref.AgentID}, true, "")
	return reply.CompactStatus, err
}

func (h *Hub) contextRequest(ctx context.Context, worker string, workspace protocol.WorkspaceID, agents []protocol.AgentID, compact bool, action string) (centerprotocol.WorkerContextReply, error) {
	h.mu.Lock()
	s := h.sessions[worker]
	h.mu.Unlock()
	if s == nil {
		return centerprotocol.WorkerContextReply{}, ErrNoWorker
	}
	if workspace == "" || len(agents) == 0 || len(agents) > centerprotocol.MaxContextAgents {
		return centerprotocol.WorkerContextReply{}, errors.New("invalid context request")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := h.Identity.Recheck(ctx, s.principal); err != nil {
		return centerprotocol.WorkerContextReply{}, ErrNoWorker
	}
	s.contextMu.Lock()
	if len(s.contextPending) >= 16 {
		s.contextMu.Unlock()
		return centerprotocol.WorkerContextReply{}, errors.New("worker context queries are busy")
	}
	s.contextID++
	id := s.contextID
	result := make(chan centerprotocol.WorkerContextReply, 1)
	s.contextPending[id] = result
	s.contextMu.Unlock()
	defer func() {
		s.contextMu.Lock()
		delete(s.contextPending, id)
		s.contextMu.Unlock()
	}()

	raw, err := json.Marshal(centerprotocol.WorkerContextRequest{RequestID: id, Action: action, Workspace: workspace, Agents: agents, Compact: compact})
	if err != nil {
		return centerprotocol.WorkerContextReply{}, err
	}
	if err := ctx.Err(); err != nil {
		return centerprotocol.WorkerContextReply{}, err
	}
	// Browser cancellation stops waiting for the reply without canceling the shared socket write.
	writeCtx, stopWrite := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	err = s.conn.Write(writeCtx, websocket.MessageText, raw)
	stopWrite()
	if err != nil {
		return centerprotocol.WorkerContextReply{}, err
	}
	select {
	case usage := <-result:
		return usage, nil
	case <-ctx.Done():
		return centerprotocol.WorkerContextReply{}, ctx.Err()
	case <-s.closed:
		return centerprotocol.WorkerContextReply{}, ErrNoWorker
	}
}

func (s *session) receiveContext(reply centerprotocol.WorkerContextReply) {
	s.contextMu.Lock()
	defer s.contextMu.Unlock()
	if result := s.contextPending[reply.RequestID]; result != nil {
		delete(s.contextPending, reply.RequestID)
		result <- reply
	}
}

func (h *Hub) Control(ctx context.Context, worker string, workspace protocol.WorkspaceID, agents []protocol.AgentID, action string) ([]protocol.AgentSnapshot, error) {
	reply, err := h.contextRequest(ctx, worker, workspace, agents, false, action)
	return reply.States, err
}
