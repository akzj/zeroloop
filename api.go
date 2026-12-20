// Package zeroloop schedules model-driven agents in response to external events.
package zeroloop

import (
	"context"

	"github.com/akzj/zeroloop/checkpoint"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/mailbox"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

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
	Status(context.Context, AgentRef) (Status, error)
	Stop(context.Context, AgentRef) error
	Resume(context.Context, AgentRef) error
	// ApplyActiveContext replaces the model-facing context prefix with summary
	// and keeps history from fromSeq onward. Compaction schemes live outside
	// the engine; hosts call this after their Compactor returns. Clears
	// ModelState so adapters do not continue into the compacted-away prefix.
	ApplyActiveContext(ctx context.Context, ref AgentRef, summary string, fromSeq history.Seq) error
	Close(context.Context) error
}

// Handler accepts output for the host. It may synchronously Post a result,
// but should hand off long-running tools. Deduplicate retries by agent and ID.
// Model and Handler callbacks should honor cancellation and may run concurrently.
// A callback that needs to shut down the engine should ask its host to call Close.
type Handler interface {
	Handle(context.Context, AgentRef, Delivery) error
}

type Mailbox = mailbox.Mailbox

// Wakeups carries ready-to-check hints. Notify must be nonblocking with respect
// to consumers and may coalesce unread hints. Next returns an error only when
// its context is cancelled.
type Wakeups interface {
	Notify(AgentRef)
	Next(context.Context) (AgentRef, error)
}

// UpdateContext is an optional host hook at a model boundary. The hook may
// synchronously apply a new active context using apply, or leave it unchanged.
// The engine does not choose when or how to compact. Apply is scoped to this
// invocation and rejects a stopped run or a changed checkpoint.
type UpdateContext func(ctx context.Context, input ModelInput, usage *modelcontext.Usage, apply func(summary string, from history.Seq) error)

type Options struct {
	// Deprecated: runs are dispatched to per-agent goroutines. Workers is ignored.
	Workers       int
	Model         Model
	Handler       Handler
	Store         Store
	Mailbox       Mailbox
	Wakeups       Wakeups
	UpdateContext UpdateContext
}
