package centerprotocol

import (
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

type ChatKind string

const (
	ChatUser      ChatKind = "user"
	ChatAssistant ChatKind = "assistant"
	ChatSystem    ChatKind = "system"
)

const (
	FailureModelTimeout     = "model_timeout"
	FailureModelRate        = "model_rate_limit"
	FailureModelUnavailable = "model_unavailable"
	FailureModelNetwork     = "model_network_denied"
	FailureModelRejected    = "model_rejected"
	FailureModelInput       = "model_input"
	FailureModelOutput      = "model_output"
	FailureTool             = "tool"
)

type AgentRunFailure struct {
	Code string `json:"code,omitempty"`
	ChatRef
	NoticeID string `json:"notice_id"`
}

type ChatMessage struct {
	Images       *ImageRef             `json:"images,omitempty"`
	ID           string                `json:"id"`
	WorkspaceID  string                `json:"workspace_id"`
	AgentID      string                `json:"agent_id"`
	Kind         ChatKind              `json:"kind"`
	Text         string                `json:"text"`
	At           time.Time             `json:"at"`
	Author       *centerpolicy.Subject `json:"author,omitempty"`
	FromAgent    string                `json:"from_agent,omitempty"`
	Delivery     string                `json:"delivery,omitempty"`
	WorkspaceSeq uint64                `json:"workspace_seq,omitempty"`
	AgentSeq     uint64                `json:"agent_seq,omitempty"`
	PeerDepth    int                   `json:"peer_depth,omitempty"`
}

type ChatPage struct {
	Messages        []ChatMessage `json:"messages"`
	Next            int           `json:"next"`
	ReceivedThrough uint64        `json:"received_through"`
}
