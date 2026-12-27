package centerprotocol

import "github.com/akzj/zeroloop/protocol"

const MaxContextAgents = 64

type WorkerContextRequest struct {
	Action    string               `json:"action,omitempty"`
	Compact   bool                 `json:"compact,omitempty"`
	RequestID uint64               `json:"context_request_id"`
	Workspace protocol.WorkspaceID `json:"workspace_id"`
	Agents    []protocol.AgentID   `json:"agent_ids"`
}

type WorkerContextReply struct {
	States        []protocol.AgentSnapshot `json:"states,omitempty"`
	CompactStatus string                   `json:"compact_status,omitempty"`
	RequestID     uint64                   `json:"context_request_id"`
	Usage         []protocol.AgentContext  `json:"usage"`
}

const WorkerSubprotocol = "zeroloop.worker.v4"
const WorkerPath = "/v1/worker"

type WorkerReceipt struct {
	WorkspaceID string `json:"workspace_id"`
	Through     uint64 `json:"through_seq"`
}

func ValidInboxBatch(batch []InboxDelivery) bool {
	if len(batch) == 0 || len(batch) > MaxInboxBatch {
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
