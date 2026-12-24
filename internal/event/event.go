// Package event defines lossy hints about committed business state.
// Consumers must authorize and reconcile reads independently of delivery.
package event

import "context"

type Type string

const (
	InboxAvailable     Type = "inbox.available"
	JobCancelRequested Type = "job.cancel.requested"
	NodeStateChanged   Type = "node.state.changed"
	ChatMessageCreated Type = "chat.message.created"
	ChatReceiptUpdated Type = "chat.receipt.updated"
	ToolCallUpdated    Type = "tool.call.updated"
	JobAvailable       Type = "job.available"
	JobStateChanged    Type = "job.state.changed"
	JobOutputUpdated   Type = "job.output.updated"
)

type Event struct {
	Type        Type   `json:"type"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
	WorkerID    string `json:"worker_id,omitempty"`
	ExecutorID  string `json:"executor_id,omitempty"`
	JobID       string `json:"job_id,omitempty"`
}

// Publish must not wait for consumers or perform network I/O.
type Publisher interface{ Publish(Event) }
type Subscriber interface {
	Subscribe(context.Context) <-chan Event
}
