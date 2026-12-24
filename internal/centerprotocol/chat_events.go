package centerprotocol

import (
	"context"
	"errors"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

var (
	ErrAgentEventsInvalid  = errors.New("invalid agent event subscription")
	ErrAgentEventsNotFound = errors.New("agent event subscription not found")
	ErrAgentEventsCursor   = errors.New("agent event cursor no longer valid")
)

// AgentEventSource reads committed conversation changes for an authorized owner.
// An empty ToolsVersion requests the initial page and tool snapshot.
type AgentEventSource interface {
	ReadAgentEvents(context.Context, AgentEventsRequest) (AgentEvents, error)
}

type AgentEventsRequest struct {
	Owner           centerpolicy.Subject
	Ref             ChatRef
	After           *int `json:",omitempty"` // nil starts from recent history
	ReceivedThrough uint64
	ToolsVersion    string // opaque token from the last tool snapshot
}

type AgentEvents struct {
	More         bool
	Page         *ChatPage   `json:",omitempty"`
	Tools        *[]ToolCall `json:",omitempty"`
	ToolsVersion string      `json:",omitempty"`
}

// AgentHint is a lossy invalidation. Receipts apply to the whole workspace.
type AgentHint struct {
	Type        string `json:"type"`
	WorkspaceID string `json:"workspace_id"`
	AgentID     string `json:"agent_id,omitempty"`
}

const (
	MessageCreated = "chat.message.created"
	ReceiptUpdated = "chat.receipt.updated"
	ToolUpdated    = "tool.call.updated"
	JobUpdated     = "job.state.changed"
)
