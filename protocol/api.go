// Package protocol defines provider-independent agent identities and messages.
package protocol

import "encoding/json"

type (
	WorkspaceID string
	AgentID     string
	EventSeq    uint64
	Revision    uint64
)

type AgentRef struct {
	WorkspaceID WorkspaceID `json:"workspace_id"`
	AgentID     AgentID     `json:"agent_id"`
}

type MessageKind string

const (
	UserMessage      MessageKind = "user"
	ExternalEvent    MessageKind = "external"
	ToolResult       MessageKind = "tool_result"
	AssistantMessage MessageKind = "assistant"
	ToolCall         MessageKind = "tool_call"
	Wait             MessageKind = "wait"
)

// Event is an inbound message. ID must remain stable when the sender retries.
type Event struct {
	ID      string          `json:"id"`
	Kind    MessageKind     `json:"kind"`
	CallID  string          `json:"call_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type QueuedEvent struct {
	Seq EventSeq `json:"seq"`
	Event
}

// Message represents an inbound event or an item emitted by the model. The
// engine fills in EventID and EventSeq for inbound messages.
type Message struct {
	Kind     MessageKind     `json:"kind"`
	EventID  string          `json:"event_id,omitempty"`
	EventSeq EventSeq        `json:"event_seq,omitempty"`
	CallID   string          `json:"call_id,omitempty"`
	ToolName string          `json:"tool_name,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}
