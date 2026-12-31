// Package engine schedules model-driven agents in response to external events.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

// ErrRetryDelivery keeps a committed delivery pending and releases the runner
// until a later retry. Use it when the external receiver may be unavailable.
var ErrRetryDelivery = errors.New("retry pending delivery")

var (
	ErrClosed        = protocol.ErrClosed
	ErrNotFound      = protocol.ErrNotFound
	ErrExists        = protocol.ErrExists
	ErrInvalid       = protocol.ErrInvalid
	ErrInvalidState  = protocol.ErrInvalidState
	ErrConflict      = protocol.ErrConflict
	ErrModelProtocol = protocol.ErrModelProtocol
)

// Core contracts are exposed here for callers assembling an engine. Their
// owning packages are protocol, checkpoint, history and modelcontext.
type (
	WorkspaceID   = protocol.WorkspaceID
	AgentID       = protocol.AgentID
	EventSeq      = protocol.EventSeq
	Revision      = protocol.Revision
	AgentRef      = protocol.AgentRef
	MessageKind   = protocol.MessageKind
	Event         = protocol.Event
	QueuedEvent   = protocol.QueuedEvent
	Message       = protocol.Message
	State         = checkpoint.State
	Status        = checkpoint.Status
	Delivery      = checkpoint.Delivery
	ModelExchange = checkpoint.ModelExchange
	Checkpoint    = checkpoint.Checkpoint
	AgentRecord   = checkpoint.AgentRecord
	Store         = checkpoint.Store
	Model         = modelcontext.Model
	ModelInput    = modelcontext.Input
	ModelOutput   = modelcontext.Output
)

const (
	Waiting          = checkpoint.Waiting
	Running          = checkpoint.Running
	Stopped          = checkpoint.Stopped
	UserMessage      = protocol.UserMessage
	ExternalEvent    = protocol.ExternalEvent
	ToolResult       = protocol.ToolResult
	AssistantMessage = protocol.AssistantMessage
	ToolCall         = protocol.ToolCall
	Wait             = protocol.Wait
)

// Engine owns the runs it schedules. A successful Post is independent of the
// caller's context. Close cancels runs and waits for them to return.
type Engine interface {
	CreateWorkspace(context.Context, WorkspaceID) error
	CreateAgent(context.Context, AgentRef) error
	Post(context.Context, AgentRef, Event) (EventSeq, error)
	// RequestCompact schedules one context update at the next safe boundary.
	RequestCompact(context.Context, AgentRef) error
	Status(context.Context, AgentRef) (Status, error)
	Stop(context.Context, AgentRef) error
	Resume(context.Context, AgentRef) error
	// ApplyActiveContext installs working memory and adds omitted sequences.
	// An empty summary and removal list clears the active-context changes.
	ApplyActiveContext(ctx context.Context, ref AgentRef, summary string, remove []history.Seq) error
	Close(context.Context) error
}

// Handler accepts output for the host. It may synchronously Post a result,
// but should hand off long-running tools. Deduplicate retries by agent and ID.
// Model and Handler callbacks should honor cancellation and may run concurrently.
// A callback that needs to shut down the engine should ask its host to call Close.
type Handler interface {
	Handle(context.Context, AgentRef, Delivery) error
}

// UpdateContext is an optional host hook at a model boundary. The hook may
// synchronously apply a new active context using apply, or leave it unchanged.
// The engine does not choose when or how to compact. Apply is scoped to this
// invocation and rejects a stopped run or a changed checkpoint.
type UpdateContext func(ctx context.Context, input ModelInput, usage *modelcontext.Usage, apply func(summary string, remove []history.Seq) error)

type responseContextKey struct{}

// SetResponding marks the first visible assistant text, or resets on a new
// inference attempt. Private reasoning and tool arguments are never previews.
func SetResponding(ctx context.Context, responding bool) {
	if report, ok := ctx.Value(responseContextKey{}).(func(bool)); ok {
		report(responding)
	}
}

type compactionContextKey struct{}
type compactDelayKey struct{}

// DeferCompaction asks the engine to release its run slot and retry the
// context update before inference. It does not consume a model recovery probe.
func DeferCompaction(ctx context.Context, until time.Time) {
	if deferUntil, ok := ctx.Value(compactDelayKey{}).(func(time.Time)); ok {
		deferUntil(until)
	}
}

// SetCompacting reports progress from an UpdateContext hook. The engine clears
// the live phase when the hook returns.
func SetCompacting(ctx context.Context, active bool) {
	if report, ok := ctx.Value(compactionContextKey{}).(func(bool)); ok {
		report(active)
	}
}

type Options struct {
	// DeliveryGroup assigns independent per-turn concurrency budgets.
	// An empty group is an ordering barrier. Zero limit preserves serial delivery.
	DeliveryGroup func(Delivery) string
	DeliveryLimit int
	// MaxActive bounds resident runs. Zero uses 32.
	MaxActive      int
	WorkspaceLimit func(context.Context, AgentRef) (int, error)
	Model          Model
	Handler        Handler
	Store          Store
	UpdateContext  UpdateContext
	// ProjectModelState retains adapter metadata for surviving history only. Nil resets it.
	ProjectModelState func(json.RawMessage, []history.Seq) json.RawMessage
	// ContextNotes captures host-owned historical notes only when replacing the active context.
	ContextNotes func(context.Context, AgentRef) (string, error)
	// OnStateChange receives live transitions in order for each Agent.
	// Implementations must be nonblocking and may drop observations.
	OnStateChange func(protocol.AgentStateChange)
	// OnWait observes an explicit committed wait after the preceding deliveries.
	// It never queues a tool result or wakes the agent.
	OnWait func(context.Context, AgentRef, Delivery)
	// ReportRunFailure delivers a persisted notice identified within the Agent.
	// An error retries the same notice. Receivers must deduplicate by ID.
	// The last argument is the optional, non-sensitive FailureCode supplied by the host error.
	ReportRunFailure func(context.Context, AgentRef, string, string) error
}
