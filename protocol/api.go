// Package protocol defines provider-independent agent identities and messages.
package protocol

import (
	"encoding/json"
	"time"
)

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
	LegacyWait       MessageKind = "wait" // Read-only historical tool entry.
)

// Event is an inbound message. ID must remain stable when the sender retries.
type Event struct {
	ID      string          `json:"id"`
	Kind    MessageKind     `json:"kind"`
	CallID  string          `json:"call_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	// OriginID identifies the authenticated input underlying a derived event.
	OriginID string `json:"origin_id,omitempty"`
	// Center deliveries carry their source position independently of the local mailbox sequence.
	WorkspaceSeq uint64 `json:"workspace_seq,omitempty"`
	AgentSeq     uint64 `json:"agent_seq,omitempty"`
}

type QueuedEvent struct {
	Seq        EventSeq  `json:"seq"`
	ReceivedAt time.Time `json:"received_at,omitzero"`
	Event
}

// AssistantPhase separates visible progress and answers from unmarked legacy drafts.
type AssistantPhase string

const (
	Commentary  AssistantPhase = "commentary"
	FinalAnswer AssistantPhase = "final_answer"
)

// Message represents an inbound event or an item emitted by the model. The
// engine fills in EventID and EventSeq for inbound messages.
type Message struct {
	Phase AssistantPhase `json:"phase,omitempty"`
	// At is when an event entered the mailbox or a model output was accepted.
	At           time.Time       `json:"at,omitzero"`
	Kind         MessageKind     `json:"kind"`
	EventID      string          `json:"event_id,omitempty"`
	EventSeq     EventSeq        `json:"event_seq,omitempty"`
	WorkspaceSeq uint64          `json:"workspace_seq,omitempty"`
	AgentSeq     uint64          `json:"agent_seq,omitempty"`
	CallID       string          `json:"call_id,omitempty"`
	ToolName     string          `json:"tool_name,omitempty"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

// AgentState is a live observation. Compaction is local to one activation.
type AgentState string

const (
	AgentRecovering AgentState = "recovering"
	AgentFailed     AgentState = "failed"
	AgentOffline    AgentState = "offline"
	AgentUnknown    AgentState = "unknown"
	AgentThinking   AgentState = "thinking"
	AgentResponding AgentState = "responding"
	AgentExecuting  AgentState = "executing"
	AgentIdle       AgentState = "idle"
	AgentStopped    AgentState = "stopped"
	AgentCompacting AgentState = "compacting"
)

type AgentStateChange struct {
	Instance      string `json:"instance,omitempty"`
	Sequence      uint64 `json:"sequence,omitempty"`
	CompactResult string `json:"compact_result,omitempty"`
	AgentRef
	State AgentState `json:"state"`
}

// AgentSnapshot deliberately excludes raw failures, messages and model state.
type AgentSnapshot struct {
	LastSkill string `json:"last_skill,omitempty"`
	AgentStateChange
	Revision    Revision  `json:"revision"`
	Pending     int       `json:"pending"`
	Deliveries  int       `json:"deliveries"`
	TotalTokens int64     `json:"total_tokens,omitempty"`
	Limit       int64     `json:"auto_compact_limit,omitempty"`
	StopReason  string    `json:"stop_reason,omitempty"`
	Failure     string    `json:"failure_code,omitempty"`
	RetryAt     time.Time `json:"retry_at,omitzero"`
	Attempts    int       `json:"recovery_attempts,omitempty"`
	CanStop     bool      `json:"can_stop"`
	CanResume   bool      `json:"can_resume"`
	CanCompact  bool      `json:"can_compact"`
}
