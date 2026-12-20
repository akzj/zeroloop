// Package zeroloop schedules model-driven agents in response to external events.
package zeroloop

import (
	"context"
	"encoding/json"
	"errors"
)

var (
	ErrClosed        = errors.New("engine is closed")
	ErrNotFound      = errors.New("resource not found")
	ErrExists        = errors.New("resource already exists")
	ErrInvalid       = errors.New("invalid argument")
	ErrInvalidState  = errors.New("invalid agent state")
	ErrConflict      = errors.New("conflicting event or checkpoint")
	ErrModelProtocol = errors.New("invalid model response")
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

type State string

const (
	Waiting State = "waiting"
	Running State = "running"
	Stopped State = "stopped"
)

type Status struct {
	State    State
	Revision Revision
	// Pending is the number of events after the checkpoint's consumption cursor.
	Pending         int
	ResumeRequested bool
	// Failure describes the last run failure. It is cleared on explicit resume.
	Failure string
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

type ModelInput struct {
	Agent      AgentRef
	Messages   []Message
	ModelState json.RawMessage
}

// ModelOutput contains one complete model response. Wait must appear alone.
// ModelState replaces the previous provider-specific continuation data.
type ModelOutput struct {
	Messages   []Message
	ModelState json.RawMessage
}

// Delivery.ID is stable across retries and unique within an agent.
type Delivery struct {
	ID      string  `json:"id"`
	Message Message `json:"message"`
}

type Checkpoint struct {
	State           State           `json:"state"`
	ResumeRequested bool            `json:"resume_requested,omitempty"`
	Failure         string          `json:"failure,omitempty"`
	Messages        []Message       `json:"messages,omitempty"`
	ConsumedThrough EventSeq        `json:"consumed_through,omitempty"`
	ModelState      json.RawMessage `json:"model_state,omitempty"`
	// ToolCalls maps a call ID to its result event ID. An empty value means
	// the call has been issued and no result has been consumed.
	ToolCalls  map[string]string `json:"tool_calls,omitempty"`
	Deliveries []Delivery        `json:"deliveries,omitempty"`
}

type AgentRecord struct {
	Revision   Revision   `json:"revision"`
	Checkpoint Checkpoint `json:"checkpoint"`
}

// Engine owns the runs it schedules. A successful Post is independent of the
// caller's context. Close cancels runs and waits for them to return.
type Engine interface {
	CreateWorkspace(context.Context, WorkspaceID) error
	CreateAgent(context.Context, AgentRef) error
	Post(context.Context, AgentRef, Event) (EventSeq, error)
	Status(context.Context, AgentRef) (Status, error)
	Stop(context.Context, AgentRef) error
	Resume(context.Context, AgentRef) error
	Close(context.Context) error
}

// Model returns a completed response. It must not dispatch tool calls itself.
type Model interface {
	Generate(context.Context, ModelInput) (ModelOutput, error)
}

// Handler accepts output for the host. It may synchronously Post a result,
// but should hand off long-running tools. Deduplicate retries by agent and ID.
// Model and Handler callbacks should honor cancellation and may run concurrently.
// A callback that needs to shut down the engine should ask its host to call Close.
type Handler interface {
	Handle(context.Context, AgentRef, Delivery) error
}

// Store returns caller-owned records. Commit atomically saves a checkpoint
// at the expected revision and preserves any newer unread mailbox events.
type Store interface {
	CreateWorkspace(context.Context, WorkspaceID) error
	CreateAgent(context.Context, AgentRef, Checkpoint) error
	Load(context.Context, AgentRef) (AgentRecord, error)
	Commit(context.Context, AgentRef, Revision, Checkpoint) (Revision, error)
	ListAgents(context.Context) ([]AgentRef, error)
}

// Mailbox atomically appends or deduplicates an event, returning its sequence.
// ReadAfter returns caller-owned events in sequence order without consuming them.
type Mailbox interface {
	Append(context.Context, AgentRef, Event) (EventSeq, error)
	ReadAfter(context.Context, AgentRef, EventSeq) ([]QueuedEvent, error)
}

// Wakeups carries ready-to-check hints. Notify must be nonblocking with respect
// to consumers and may coalesce unread hints. Next supports concurrent workers
// and returns an error only when its context is cancelled.
type Wakeups interface {
	Notify(AgentRef)
	Next(context.Context) (AgentRef, error)
}

type Options struct {
	Workers int
	Model   Model
	Handler Handler
	Store   Store
	Mailbox Mailbox
	Wakeups Wakeups
}
