package centerworker

import (
	"context"
	"errors"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/rpc"
	"github.com/akzj/zeroloop/protocol"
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
	reply, err := s.pending.Call(ctx, func(id uint64) error {
		// A caller abandoning its wait must not abort a shared WebSocket write.
		writeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		return centerprotocol.SendWorker(writeCtx, s.conn, "request", centerprotocol.ContextMethod, id, centerprotocol.WorkerContextRequest{Action: action, Workspace: workspace, Agents: agents, Compact: compact})
	})
	if reply.Busy {
		return centerprotocol.WorkerContextReply{}, rpc.ErrBusy
	}
	if errors.Is(err, rpc.ErrClosed) {
		err = ErrNoWorker
	}
	return reply, err
}

func (h *Hub) Control(ctx context.Context, worker string, workspace protocol.WorkspaceID, agents []protocol.AgentID, action string) ([]protocol.AgentSnapshot, error) {
	reply, err := h.contextRequest(ctx, worker, workspace, agents, false, action)
	return reply.States, err
}
