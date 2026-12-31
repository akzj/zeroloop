package centerprotocol

import (
	"github.com/akzj/zeroloop/protocol"
)

type ChatRef struct {
	WorkspaceID string `json:"workspace_id"`
	AgentID     string `json:"agent_id"`
}

type BranchPoint struct {
	AgentID   string `json:"agent_id"`
	MessageID string `json:"message_id"`
}

type InboxDelivery struct {
	Branch *BranchPoint `json:"branch,omitempty"`
	ChatRef
	protocol.Event `json:"event"`
}

const MaxInboxBatch = 8
