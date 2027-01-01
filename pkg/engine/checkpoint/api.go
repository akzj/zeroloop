// Package checkpoint defines runtime state and its transactional persistence contract.
package checkpoint

import (
	"context"
	"encoding/json"
	"time"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

type State string

const (
	Idle    State = "idle"
	Running State = "running"
	Stopped State = "stopped"
)

// Older stores use "waiting" for the same durable idle boundary.
func (s *State) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		return err
	}
	if name == "waiting" {
		*s = Idle
	} else {
		*s = State(name)
	}
	return nil
}

type Recovery struct {
	Code     string    `json:"code"`
	Attempts int       `json:"attempts"`
	Next     time.Time `json:"next"`
}
type Status struct {
	CompactRetryAt time.Time `json:"compact_retry_at,omitzero"`
	StopReason     string    `json:"stop_reason,omitempty"`
	RetryAfter     time.Time `json:"retry_after,omitzero"`
	Instance       string
	Sequence       uint64
	Activity       protocol.AgentState // Live only, never restored from a checkpoint.
	Deliveries     int
	HistoryThrough history.Seq
	FailureCode    string
	Recovery       *Recovery
	State          State
	Revision       protocol.Revision
	// Pending is the number of events after the checkpoint's consumption cursor.
	Pending         int
	ResumeRequested bool
	// Failure describes the last run failure. It is cleared on explicit resume.
	Failure        string
	ContextVersion uint64              `json:"context_version,omitempty"`
	ContextUsage   *modelcontext.Usage `json:"context_usage,omitempty"`
}

// Delivery.ID is stable across retries and unique within an agent.
type Delivery struct {
	ModelDuration time.Duration    `json:"model_duration,omitempty"`
	ID            string           `json:"id"`
	Message       protocol.Message `json:"message"`
	SourceEventID string           `json:"source_event_id,omitempty"`
}

// ModelExchange retains the last provider request/response for debugging.
type ModelExchange struct {
	Request  json.RawMessage `json:"request,omitempty"`
	Response json.RawMessage `json:"response,omitempty"`
}

// SnapshotReader reads status and its matching mailbox count atomically.
type SnapshotReader interface {
	ReadSnapshot(context.Context, protocol.AgentRef) (Status, error)
}

// RuntimeReader skips model input material for scheduling, control, and
// delivery. A runtime-only commit must preserve the continuation.
type RuntimeReader interface {
	LoadRuntime(context.Context, protocol.AgentRef) (AgentRecord, error)
}

type Checkpoint struct {
	ModelStateVersion  uint64    `json:"model_state_binding_version,omitempty"`
	ArchiveFence       bool      `json:"archive_fence,omitempty"`
	LifecycleVersion   uint64    `json:"lifecycle_version,omitempty"`
	PreserveModelState bool      `json:"-"`
	ContextVersion     uint64    `json:"context_version,omitempty"`
	CompactRetryAt     time.Time `json:"compact_retry_at,omitzero"`
	StopReason         string    `json:"stop_reason,omitempty"`
	RunStarted         time.Time `json:"run_started,omitzero"`
	// Keep the on-disk key so an interrupted final delivery still parks on replay.
	ParkAfterDelivery bool              `json:"wait_after_delivery,omitempty"`
	Recovery          *Recovery         `json:"model_recovery,omitempty"`
	FailureCode       string            `json:"failure_code,omitempty"`
	PausedIdle        bool              `json:"paused_idle,omitempty"`
	CompactRequested  bool              `json:"compact_requested,omitempty"`
	CompactOnly       bool              `json:"compact_only,omitempty"`
	State             State             `json:"state"`
	ResumeRequested   bool              `json:"resume_requested,omitempty"`
	Failure           string            `json:"failure,omitempty"`
	FailureNoticeCode string            `json:"failure_notice_code,omitempty"`
	FailureNoticeID   string            `json:"failure_notice_id,omitempty"`
	HistoryThrough    history.Seq       `json:"history_through,omitempty"`
	ConsumedThrough   protocol.EventSeq `json:"consumed_through,omitempty"`
	SourceEventID     string            `json:"source_event_id,omitempty"`
	RetryAfter        time.Time         `json:"retry_after,omitzero"`
	// LastModelInputThrough advances when a response is accepted, to the
	// history tail of its request before appending its output.
	LastModelInputThrough history.Seq `json:"last_model_input_through,omitempty"`
	// Load resolves SnapshotRef into the working view. Only the reference is
	// published with the mutable checkpoint.
	SnapshotRef    *history.Selection  `json:"snapshot,omitempty"`
	ContextNotes   string              `json:"-"`
	ContextSummary string              `json:"-"`
	ModelState     json.RawMessage     `json:"model_state,omitempty"`
	ContextUsage   *modelcontext.Usage `json:"context_usage,omitempty"`
	// LastExchange and ClearExchange are transient commit inputs for the
	// optional diagnostic payload. Ordinary commits leave the slot untouched.
	LastExchange  *ModelExchange `json:"-"`
	ClearExchange bool           `json:"-"`
	// ToolCalls maps a call ID to its result event ID. An empty value means
	// the call has been issued and no result has been consumed.
	ToolCalls  map[string]string `json:"tool_calls,omitempty"`
	Deliveries []Delivery        `json:"deliveries,omitempty"`
}

type AgentRecord struct {
	Revision   protocol.Revision `json:"revision"`
	Checkpoint Checkpoint        `json:"checkpoint"`
}

// StatusReader is an optional Store fast path. It returns caller-owned
// checkpoint status (without Pending) and the checkpoint's consumed cursor.
type StatusReader interface {
	ReadCheckpointStatus(context.Context, protocol.AgentRef) (Status, protocol.EventSeq, error)
}

// Store returns caller-owned records. Commit atomically saves a checkpoint
// and appends the supplied messages at the expected revision. HistoryThrough
// must equal the old history tail plus the number of appended messages. Commit
// preserves newer unread mailbox events and may remove consumed ones.
type Store interface {
	history.Reader
	// Append atomically appends or deduplicates an event and updates readiness.
	// It returns the sequence assigned to the event.
	Append(context.Context, protocol.AgentRef, protocol.Event) (protocol.EventSeq, error)
	// ReadAfter returns caller-owned events in sequence order without consuming them.
	ReadAfter(context.Context, protocol.AgentRef, protocol.EventSeq) ([]protocol.QueuedEvent, error)
	// PendingCount counts the same events that ReadAfter would return.
	PendingCount(context.Context, protocol.AgentRef, protocol.EventSeq) (int, error)
	CreateWorkspace(context.Context, protocol.WorkspaceID) error
	CreateAgent(context.Context, protocol.AgentRef, Checkpoint) error
	Load(context.Context, protocol.AgentRef) (AgentRecord, error)
	Commit(context.Context, protocol.AgentRef, protocol.Revision, Checkpoint, []protocol.Message) (protocol.Revision, error)
	// ListRunnable includes interrupted Running agents, ordered by readiness.
	ListRunnable(context.Context, int) ([]protocol.AgentRef, error)
	// Park clears readiness only when the current mailbox and deliveries are empty.
	Park(context.Context, protocol.AgentRef, protocol.Revision) (bool, error)
}
