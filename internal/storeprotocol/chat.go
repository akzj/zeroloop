package storeprotocol

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/protocol"
)

type BranchPoint = centerprotocol.BranchPoint

type Workspace struct {
	ID        string               `json:"id"`
	Owner     centerpolicy.Subject `json:"owner"`
	CreatedAt time.Time            `json:"created_at"`
}

const (
	ActiveAgent = "active"
	Archiving   = "archiving"
	Archived    = "archived"
	Restoring   = "restoring"
)

type ArchiveQuery struct {
	Owner             centerpolicy.Subject
	Search, Workspace string
	Offset, Limit     int
}
type ArchivePage struct {
	Items []Agent `json:"items"`
	Total int     `json:"total"`
}
type LifecycleRequest struct {
	Owner centerpolicy.Subject
	ChatRef
	Archive     bool
	ReleaseJobs bool
	Expected    *uint64
}
type Agent struct {
	ParentID         string       `json:"parent_agent_id,omitempty"`
	ChildProfile     string       `json:"child_profile_id,omitempty"`
	ShareExecutors   bool         `json:"share_executors,omitempty"`
	BindingVersion   uint64       `json:"binding_version"`
	Lifecycle        string       `json:"lifecycle"`
	LifecycleVersion uint64       `json:"lifecycle_version"`
	ArchivedAt       *time.Time   `json:"archived_at,omitempty"`
	Branch           *BranchPoint `json:"branch,omitempty"`
	ProfileID        string       `json:"llm_profile_id,omitempty"`
	Model            string       `json:"model,omitempty"`
	WorkspaceID      string       `json:"workspace_id"`
	ID               string       `json:"agent_id"`
	Name             string       `json:"name"`
	CreatedAt        time.Time    `json:"created_at"`
}
type Chat interface {
	CreateWorkspace(context.Context, centerpolicy.Subject, string) (Workspace, error)
	ListWorkspaces(context.Context, centerpolicy.Subject) ([]Workspace, error)
	CreateAgent(context.Context, centerpolicy.Subject, string, string, string) (Agent, error)
	ListAgents(context.Context, centerpolicy.Subject, string) ([]Agent, error)
	AppendMessage(context.Context, centerpolicy.Subject, ChatMessage) (ChatMessage, error)
	ListMessages(context.Context, centerpolicy.Subject, string, string, int) ([]ChatMessage, error)
	MessagePage(context.Context, ChatMessageListRequest) (ChatPage, error)
}

type ChatOrigin struct {
	ImageDigest string `json:"image_digest,omitempty"`
	ChatRef
	WorkerID string
	EventID  string
}

type WorkspaceContextRoute struct {
	Inactive []protocol.AgentID
	Versions map[protocol.AgentID]uint64
	WorkerID string
	Agents   []protocol.AgentID
}

func ChatDelivery(msg ChatMessage) InboxDelivery {
	event := protocol.Event{ID: "chat:" + msg.ID, Kind: protocol.UserMessage, OriginID: msg.ID}
	event.Payload, _ = json.Marshal(msg.Text)
	if msg.Images != nil {
		event.Payload, _ = json.Marshal(centerprotocol.ImageMessage{ID: msg.ID, Text: msg.Text, Images: *msg.Images})
	}
	if msg.FromAgent != "" {
		event.Kind = protocol.ExternalEvent
		payload := map[string]string{"type": "recv_from", "from": msg.FromAgent, "text": msg.Text}
		if strings.HasPrefix(msg.ID, "update:") {
			payload["stage"] = "update"
		}
		event.Payload, _ = json.Marshal(payload)
	}
	return InboxDelivery{ChatRef: ChatRef{WorkspaceID: msg.WorkspaceID, AgentID: msg.AgentID}, Event: event}
}

type InboxRequest struct {
	WorkerID       string `json:"worker_id"`
	AfterWorkspace string `json:"after_workspace,omitempty"`
}

type InboxReceipt struct {
	LifecycleAgent string `json:"lifecycle_agent,omitempty"`
	WorkerID       string `json:"worker_id"`
	WorkspaceID    string `json:"workspace_id"`
	Through        uint64 `json:"through_seq"`
}

type InboxQueue interface {
	NextInbox(context.Context, InboxRequest) ([]InboxDelivery, error)
	AcknowledgeInbox(context.Context, InboxReceipt) (struct{}, error)
	ResolveAgentScope(context.Context, ChatOrigin) (JobScope, error)
	ResolveAgentOwner(context.Context, ChatRef, string) (centerpolicy.Subject, error)
	ResolveWorkspaceContext(context.Context, centerpolicy.Subject, string) (WorkspaceContextRoute, error)
}

type ToolHistory interface {
	RecordToolCall(context.Context, ChatOrigin, ToolCallUpdate) (struct{}, error)
	ListToolCalls(context.Context, centerpolicy.Subject, ChatRef) ([]ToolCall, error)
}
