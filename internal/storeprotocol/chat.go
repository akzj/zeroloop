package storeprotocol

import (
	"context"
	"encoding/json"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/protocol"
)

type ChatKind string

const (
	ChatUser      ChatKind = "user"
	ChatAssistant ChatKind = "assistant"
)

type Workspace struct {
	ID        string               `json:"id"`
	Owner     centerpolicy.Subject `json:"owner"`
	CreatedAt time.Time            `json:"created_at"`
}
type Agent struct {
	WorkspaceID string    `json:"workspace_id"`
	ID          string    `json:"agent_id"`
	Name        string    `json:"name"`
	CreatedAt   time.Time `json:"created_at"`
}
type ChatMessage struct {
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
	ChatRef
	WorkerID string
	EventID  string
}

type WorkspaceContextRoute struct {
	WorkerID string
	Agents   []protocol.AgentID
}

func ChatDelivery(msg ChatMessage) InboxDelivery {
	event := protocol.Event{ID: "chat:" + msg.ID, Kind: protocol.UserMessage, OriginID: msg.ID}
	event.Payload, _ = json.Marshal(msg.Text)
	if msg.FromAgent != "" {
		event.Kind = protocol.ExternalEvent
		event.Payload, _ = json.Marshal(map[string]string{"type": "recv_from", "from": msg.FromAgent, "text": msg.Text})
	}
	return InboxDelivery{ChatRef: ChatRef{WorkspaceID: msg.WorkspaceID, AgentID: msg.AgentID}, Event: event}
}

type InboxRequest struct {
	WorkerID       string `json:"worker_id"`
	AfterWorkspace string `json:"after_workspace,omitempty"`
}

type InboxReceipt struct {
	WorkerID    string `json:"worker_id"`
	WorkspaceID string `json:"workspace_id"`
	Through     uint64 `json:"through_seq"`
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
