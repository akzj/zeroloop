// Package zeroloop provides the original import path for the agent engine.
// New code can import github.com/akzj/zeroloop/pkg/engine directly.
package zeroloop

import (
	"context"

	"github.com/akzj/zeroloop/pkg/engine"
)

type (
	WorkspaceID   = engine.WorkspaceID
	AgentID       = engine.AgentID
	EventSeq      = engine.EventSeq
	Revision      = engine.Revision
	AgentRef      = engine.AgentRef
	MessageKind   = engine.MessageKind
	Event         = engine.Event
	QueuedEvent   = engine.QueuedEvent
	Message       = engine.Message
	State         = engine.State
	Status        = engine.Status
	Delivery      = engine.Delivery
	ModelExchange = engine.ModelExchange
	Checkpoint    = engine.Checkpoint
	AgentRecord   = engine.AgentRecord
	Store         = engine.Store
	Model         = engine.Model
	ModelInput    = engine.ModelInput
	ModelOutput   = engine.ModelOutput
	Engine        = engine.Engine
	Handler       = engine.Handler
	UpdateContext = engine.UpdateContext
	Options       = engine.Options
)

const (
	Waiting          = engine.Waiting
	Running          = engine.Running
	Stopped          = engine.Stopped
	UserMessage      = engine.UserMessage
	ExternalEvent    = engine.ExternalEvent
	ToolResult       = engine.ToolResult
	AssistantMessage = engine.AssistantMessage
	ToolCall         = engine.ToolCall
	Wait             = engine.Wait
)

var (
	ErrRetryDelivery = engine.ErrRetryDelivery
	ErrClosed        = engine.ErrClosed
	ErrNotFound      = engine.ErrNotFound
	ErrExists        = engine.ErrExists
	ErrInvalid       = engine.ErrInvalid
	ErrInvalidState  = engine.ErrInvalidState
	ErrConflict      = engine.ErrConflict
	ErrModelProtocol = engine.ErrModelProtocol
)

// New creates an agent engine.
func New(ctx context.Context, options Options) (Engine, error) {
	return engine.New(ctx, options)
}

// SetCompacting reports progress from an UpdateContext hook.
func SetCompacting(ctx context.Context, active bool) {
	engine.SetCompacting(ctx, active)
}
