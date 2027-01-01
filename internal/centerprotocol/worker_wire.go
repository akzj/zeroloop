package centerprotocol

import "github.com/akzj/zeroloop/protocol"

const MaxContextAgents = 64

type WorkerContextRequest struct {
	Action    string               `json:"action,omitempty"`
	Compact   bool                 `json:"compact,omitempty"`
	Workspace protocol.WorkspaceID `json:"workspace_id"`
	Agents    []protocol.AgentID   `json:"agent_ids"`
}

type WorkerContextReply struct {
	Busy          bool                     `json:"busy,omitempty"` // Rejected before execution.
	States        []protocol.AgentSnapshot `json:"states,omitempty"`
	CompactStatus string                   `json:"compact_status,omitempty"`
	Usage         []protocol.AgentContext  `json:"usage"`
}

const WorkerSubprotocol = "zeroloop.worker"

// Profile mode must never negotiate with an older, single-model Worker.
func WorkerProtocol(profiles bool) string {
	if profiles {
		return "zeroloop.worker.profiles.v1"
	}
	return WorkerSubprotocol
}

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
		if message.Lifecycle != "" {
			return len(batch) == 1 && (message.Lifecycle == "archive" || message.Lifecycle == "unarchive") && message.WorkspaceID != "" && message.AgentID != "" && message.WorkspaceSeq != 0 && message.Event.ID == "" && message.AgentSeq == 0
		}
		if message.WorkspaceID == "" || message.WorkspaceID != first.WorkspaceID ||
			message.AgentID == "" || message.Event.ID == "" || message.AgentSeq == 0 ||
			message.WorkspaceSeq == 0 || message.WorkspaceSeq != first.WorkspaceSeq+uint64(i) {
			return false
		}
	}
	return true
}
