package centerstore

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/protocol"
)

const (
	maxChatText         = 8 << 10
	workspaceChatFormat = 1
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

type Chat interface {
	CreateWorkspace(context.Context, centerpolicy.Subject, string) (Workspace, error)
	ListWorkspaces(context.Context, centerpolicy.Subject) ([]Workspace, error)
	CreateAgent(context.Context, centerpolicy.Subject, string, string, string) (Agent, error)
	ListAgents(context.Context, centerpolicy.Subject, string) ([]Agent, error)
	AppendMessage(context.Context, centerpolicy.Subject, ChatMessage) (ChatMessage, error)
	ListMessages(context.Context, centerpolicy.Subject, string, string, int) ([]ChatMessage, error)
}

type workspaceChat struct {
	Workspace
	Format          int                  `json:"format"`
	WorkerID        string               `json:"worker_id,omitempty"`
	Agents          map[string]agentChat `json:"agents"`
	Inbox           []InboxDelivery      `json:"inbox,omitempty"`
	ReceivedThrough uint64               `json:"received_through,omitempty"`
	JobEvents       map[string]bool      `json:"job_events,omitempty"`
}

type agentChat struct {
	Agent
	InboxThrough uint64        `json:"inbox_through,omitempty"`
	Messages     []ChatMessage `json:"messages,omitempty"`
	ToolCalls    []ToolCall    `json:"tool_calls,omitempty"`
}
type ChatRef struct {
	WorkspaceID string `json:"workspace_id"`
	AgentID     string `json:"agent_id"`
}

func validSubject(s centerpolicy.Subject) bool {
	return s.Issuer != "" && s.ID != "" && len(s.Issuer) <= 2048 && len(s.ID) <= 255
}
func sameSubject(a, b centerpolicy.Subject) bool { return a == b }

func (j *JSON) chatRoot() string { return j.path + ".chat" }
func (j *JSON) prepareChat() error {
	for _, path := range []string{j.chatRoot(), j.workspaceDir(), j.pendingDir(), filepath.Join(j.chatRoot(), "job-pending")} {
		if err := jsonfile.MakeDir(path); err != nil {
			return err
		}
	}
	return nil
}

func (j *JSON) workspaceDir() string { return filepath.Join(j.chatRoot(), "workspaces") }
func (j *JSON) workspacePath(id string) string {
	return filepath.Join(j.workspaceDir(), id+".json")
}

func (j *JSON) pendingDir() string           { return filepath.Join(j.chatRoot(), "pending") }
func (j *JSON) pendingPath(id string) string { return filepath.Join(j.pendingDir(), id+".json") }

func (j *JSON) saveWorkspace(ws workspaceChat) error {
	return jsonfile.Write(j.workspacePath(ws.ID), ws)
}
func readChat(path string, out any) error {
	if err := jsonfile.Read(path, out); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotFound
		}
		return fmt.Errorf("%w: read chat record: %v", ErrUnavailable, err)
	}
	return nil
}
func (j *JSON) readWorkspace(id string) (workspaceChat, error) {
	var ws workspaceChat
	if !validID.MatchString(id) {
		return ws, ErrInvalid
	}
	err := readChat(j.workspacePath(id), &ws)
	if err == nil && (ws.Format != workspaceChatFormat || ws.ID != id || ws.Agents == nil) {
		return ws, ErrUnavailable
	}
	return ws, err
}

func (ws workspaceChat) agent(id string) (agentChat, error) {
	if !validID.MatchString(id) {
		return agentChat{}, ErrInvalid
	}
	agent, ok := ws.Agents[id]
	if !ok {
		return agentChat{}, ErrNotFound
	}
	return agent, nil
}

func (j *JSON) CreateWorkspace(ctx context.Context, owner centerpolicy.Subject, id string) (Workspace, error) {
	if !validSubject(owner) || !validID.MatchString(id) {
		return Workspace{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Workspace{}, err
	}
	if _, err := j.readWorkspace(id); err == nil {
		return Workspace{}, ErrConflict
	} else if !errors.Is(err, ErrNotFound) {
		return Workspace{}, err
	}
	ws := Workspace{ID: id, Owner: owner, CreatedAt: j.now().UTC()}
	if err := jsonfile.MakeDir(j.jobNoticeDir(id)); err != nil {
		return Workspace{}, err
	}
	return ws, j.saveWorkspace(workspaceChat{Workspace: ws, Format: workspaceChatFormat, Agents: make(map[string]agentChat)})
}
func (j *JSON) ListWorkspaces(ctx context.Context, owner centerpolicy.Subject) ([]Workspace, error) {
	if !validSubject(owner) {
		return nil, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(j.workspaceDir())
	if err != nil {
		return nil, err
	}
	out := []Workspace{}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		ws, err := j.readWorkspace(entry.Name()[:len(entry.Name())-5])
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if sameSubject(ws.Owner, owner) {
			out = append(out, ws.Workspace)
		}
	}
	return out, nil
}
func (j *JSON) CreateAgent(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID, name string) (Agent, error) {
	if !validSubject(owner) || !validID.MatchString(workspaceID) || !validID.MatchString(agentID) || !validName.MatchString(name) {
		return Agent{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Agent{}, err
	}
	ws, err := j.readWorkspace(workspaceID)
	if err != nil {
		return Agent{}, err
	}
	if ws.Owner != owner {
		return Agent{}, ErrNotFound
	}
	if _, exists := ws.Agents[agentID]; exists {
		return Agent{}, ErrConflict
	}
	a := Agent{WorkspaceID: workspaceID, ID: agentID, Name: name, CreatedAt: j.now().UTC()}
	ws.Agents[agentID] = agentChat{Agent: a}
	return a, j.saveWorkspace(ws)
}
func (j *JSON) ListAgents(ctx context.Context, owner centerpolicy.Subject, workspaceID string) ([]Agent, error) {
	if !validSubject(owner) {
		return nil, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	ws, err := j.readWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	if ws.Owner != owner {
		return nil, ErrNotFound
	}
	out := make([]Agent, 0, len(ws.Agents))
	for _, a := range ws.Agents {
		out = append(out, a.Agent)
	}
	slices.SortFunc(out, func(a, b Agent) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}
func (j *JSON) AppendMessage(ctx context.Context, owner centerpolicy.Subject, msg ChatMessage) (ChatMessage, error) {
	if !validSubject(owner) || !validID.MatchString(msg.WorkspaceID) || !validID.MatchString(msg.AgentID) ||
		(msg.Kind != ChatUser && msg.Kind != ChatAssistant) || msg.Text == "" || len(msg.Text) > maxChatText ||
		(msg.ID != "" && !validID.MatchString(msg.ID)) || msg.Delivery != "" || msg.WorkspaceSeq != 0 || msg.AgentSeq != 0 {
		return ChatMessage{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return ChatMessage{}, err
	}
	ws, err := j.readWorkspace(msg.WorkspaceID)
	if err != nil {
		return ChatMessage{}, err
	}
	if ws.Owner != owner {
		return ChatMessage{}, ErrNotFound
	}
	a, err := ws.agent(msg.AgentID)
	if err != nil {
		return ChatMessage{}, err
	}
	if msg.FromAgent != "" {
		if msg.Kind != ChatUser || msg.FromAgent == msg.AgentID || msg.PeerDepth < 1 || msg.PeerDepth > 8 {
			return ChatMessage{}, ErrInvalid
		}
		if _, err := ws.agent(msg.FromAgent); err != nil {
			return ChatMessage{}, err
		}
	} else if msg.PeerDepth != 0 {
		return ChatMessage{}, ErrInvalid
	}
	if msg.ID == "" {
		msg.ID, err = newMessageID()
		if err != nil {
			return ChatMessage{}, err
		}
	}
	for _, previous := range a.Messages {
		if previous.ID != msg.ID {
			continue
		}
		if previous.Kind == msg.Kind && previous.Text == msg.Text && previous.FromAgent == msg.FromAgent && previous.PeerDepth == msg.PeerDepth {
			return ws.messageStatus(previous), nil
		}
		return ChatMessage{}, ErrConflict
	}
	msg.At = j.now().UTC()
	if msg.Kind == ChatUser {
		if err := j.enqueueJobNotices(ctx, &ws); err != nil {
			return ChatMessage{}, err
		}
		msg.Author = &owner
		msg.Delivery = "pending"
		if err := j.markWorkspacePending(ws.ID); err != nil {
			return ChatMessage{}, err
		}
		event := ws.appendInbox(ChatDelivery(msg))
		msg.WorkspaceSeq, msg.AgentSeq = event.WorkspaceSeq, event.AgentSeq
		a = ws.Agents[msg.AgentID]
	} else {
		msg.Author = nil
	}
	a.Messages = append(a.Messages, msg)
	ws.Agents[a.ID] = a
	return msg, j.saveWorkspace(ws)
}
func (j *JSON) ListMessages(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID string, limit int) ([]ChatMessage, error) {
	if !validSubject(owner) || limit < 1 || limit > 10000 {
		return nil, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	ws, err := j.readWorkspace(workspaceID)
	if err != nil {
		return nil, err
	}
	if ws.Owner != owner {
		return nil, ErrNotFound
	}
	a, err := ws.agent(agentID)
	if err != nil {
		return nil, err
	}
	messages := a.Messages[max(0, len(a.Messages)-limit):]
	out := make([]ChatMessage, 0, len(messages))
	for _, message := range messages {
		out = append(out, ws.messageStatus(message))
	}
	return out, nil
}
func newMessageID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func (ws workspaceChat) messageStatus(msg ChatMessage) ChatMessage {
	if msg.WorkspaceSeq != 0 && msg.WorkspaceSeq <= ws.ReceivedThrough {
		msg.Delivery = "delivered"
	}
	return msg
}

type ChatOrigin struct {
	ChatRef
	WorkerID string
	EventID  string
}

func (j *JSON) ResolveAgentScope(ctx context.Context, q ChatOrigin) (JobScope, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return JobScope{}, err
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return JobScope{}, err
	}
	a, err := ws.agent(q.AgentID)
	if err != nil {
		return JobScope{}, err
	}
	return j.agentScope(ws, a, q)
}

func (j *JSON) ResolveAgentOwner(ctx context.Context, ref ChatRef, workerID string) (centerpolicy.Subject, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centerpolicy.Subject{}, err
	}
	ws, err := j.readWorkspace(ref.WorkspaceID)
	if err != nil {
		return centerpolicy.Subject{}, err
	}
	if !j.workerOwnsWorkspace(ws, workerID) {
		return centerpolicy.Subject{}, ErrFenced
	}
	if _, err := ws.agent(ref.AgentID); err != nil {
		return centerpolicy.Subject{}, err
	}
	return ws.Owner, nil
}

func (j *JSON) workerOwnsWorkspace(ws workspaceChat, workerID string) bool {
	return workerID != "" && ws.WorkerID == workerID && j.state.Workers[workerID].State == WorkerActive
}

func (j *JSON) agentScope(ws workspaceChat, a agentChat, q ChatOrigin) (JobScope, error) {
	if !j.workerOwnsWorkspace(ws, q.WorkerID) {
		return JobScope{}, ErrFenced
	}
	for _, msg := range a.Messages {
		if msg.ID == q.EventID && msg.Kind == ChatUser {
			return JobScope{User: ws.Owner, WorkspaceID: q.WorkspaceID, AgentID: q.AgentID, PeerDepth: msg.PeerDepth}, nil
		}
	}
	return JobScope{}, ErrNotFound
}

type WorkspaceContextRoute struct {
	WorkerID string
	Agents   []protocol.AgentID
}

// ResolveWorkspaceContext identifies the Worker holding this user's Agent checkpoints.
func (j *JSON) ResolveWorkspaceContext(ctx context.Context, owner centerpolicy.Subject, id string) (WorkspaceContextRoute, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return WorkspaceContextRoute{}, err
	}
	ws, err := j.readWorkspace(id)
	if err != nil {
		return WorkspaceContextRoute{}, err
	}
	if ws.Owner != owner {
		return WorkspaceContextRoute{}, ErrNotFound
	}
	if !j.workerOwnsWorkspace(ws, ws.WorkerID) {
		return WorkspaceContextRoute{}, nil
	}
	route := WorkspaceContextRoute{WorkerID: ws.WorkerID, Agents: make([]protocol.AgentID, 0, len(ws.Agents))}
	for id := range ws.Agents {
		route.Agents = append(route.Agents, protocol.AgentID(id))
	}
	slices.Sort(route.Agents)
	return route, nil
}
