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

// Lifecycle instructions use a single dedicated frame. Its sequence is the
// lifecycle version and never participates in the ordinary mailbox cursor.
type InboxDelivery struct {
	Lifecycle string       `json:"lifecycle,omitempty"`
	Branch    *BranchPoint `json:"branch,omitempty"`
	ChatRef
	protocol.Event `json:"event"`
}

const MaxInboxBatch = 8
