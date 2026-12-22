package centerprotocol

import (
	"github.com/akzj/zeroloop/protocol"
)

type ChatRef struct {
	WorkspaceID string `json:"workspace_id"`
	AgentID     string `json:"agent_id"`
}

type InboxDelivery struct {
	ChatRef
	protocol.Event `json:"event"`
}

const MaxInboxBatch = 8
