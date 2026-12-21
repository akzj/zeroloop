package centerstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/jsonfile"
)

const maxChatText = 8 << 10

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
	ID          string                `json:"id"`
	WorkspaceID string                `json:"workspace_id"`
	AgentID     string                `json:"agent_id"`
	Kind        ChatKind              `json:"kind"`
	Text        string                `json:"text"`
	At          time.Time             `json:"at"`
	Author      *centerpolicy.Subject `json:"author,omitempty"`
	FromAgent   string                `json:"from_agent,omitempty"`
	Delivery    string                `json:"delivery,omitempty"`
	PeerDepth   int                   `json:"peer_depth,omitempty"`
}

type Chat interface {
	CreateWorkspace(context.Context, centerpolicy.Subject, string) (Workspace, error)
	ListWorkspaces(context.Context, centerpolicy.Subject) ([]Workspace, error)
	CreateAgent(context.Context, centerpolicy.Subject, string, string, string) (Agent, error)
	ListAgents(context.Context, centerpolicy.Subject, string) ([]Agent, error)
	AppendMessage(context.Context, centerpolicy.Subject, ChatMessage) (ChatMessage, error)
	ListMessages(context.Context, centerpolicy.Subject, string, string, int) ([]ChatMessage, error)
}

type agentChat struct {
	Agent
	WorkerID         string        `json:"worker_id,omitempty"`
	Messages         []ChatMessage `json:"messages,omitempty"`
	DeliveredThrough int           `json:"delivered_through,omitempty"`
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
	for _, p := range []string{j.chatRoot(), filepath.Join(j.chatRoot(), "workspaces"), filepath.Join(j.chatRoot(), "pending"), j.jobNoticeDir()} {
		if err := jsonfile.MakeDir(p); err != nil {
			return err
		}
	}
	return nil
}
func (j *JSON) workspaceDir(id string) string { return filepath.Join(j.chatRoot(), "workspaces", id) }
func (j *JSON) chatPath(ref ChatRef) string {
	return filepath.Join(j.workspaceDir(ref.WorkspaceID), "agents", ref.AgentID+".json")
}
func (j *JSON) pendingPath(ref ChatRef) string {
	key := sha256.Sum256([]byte(ref.WorkspaceID + "+" + ref.AgentID))
	return filepath.Join(j.chatRoot(), "pending", hex.EncodeToString(key[:])+".json")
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
func (j *JSON) readWorkspace(id string) (Workspace, error) {
	var ws Workspace
	if !validID.MatchString(id) {
		return ws, ErrInvalid
	}
	err := readChat(filepath.Join(j.workspaceDir(id), "workspace.json"), &ws)
	return ws, err
}
func (j *JSON) readAgent(ref ChatRef) (agentChat, error) {
	var a agentChat
	if !validID.MatchString(ref.WorkspaceID) || !validID.MatchString(ref.AgentID) {
		return a, ErrInvalid
	}
	err := readChat(j.chatPath(ref), &a)
	if err == nil && (a.WorkspaceID != ref.WorkspaceID || a.ID != ref.AgentID || a.DeliveredThrough < 0 || a.DeliveredThrough > len(a.Messages)) {
		return a, ErrUnavailable
	}
	return a, err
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
	path := j.workspaceDir(id)
	if err := jsonfile.MakeDir(path); err != nil {
		return Workspace{}, err
	}
	if err := jsonfile.MakeDir(filepath.Join(path, "agents")); err != nil {
		return Workspace{}, err
	}
	ws := Workspace{ID: id, Owner: owner, CreatedAt: j.now().UTC()}
	return ws, jsonfile.Write(filepath.Join(path, "workspace.json"), ws)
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
	entries, err := os.ReadDir(filepath.Join(j.chatRoot(), "workspaces"))
	if err != nil {
		return nil, err
	}
	out := []Workspace{}
	for _, entry := range entries {
		if !entry.IsDir() || !validID.MatchString(entry.Name()) {
			continue
		}
		ws, err := j.readWorkspace(entry.Name())
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if sameSubject(ws.Owner, owner) {
			out = append(out, ws)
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
	ref := ChatRef{workspaceID, agentID}
	if _, err := j.readAgent(ref); err == nil {
		return Agent{}, ErrConflict
	} else if !errors.Is(err, ErrNotFound) {
		return Agent{}, err
	}
	a := Agent{WorkspaceID: workspaceID, ID: agentID, Name: name, CreatedAt: j.now().UTC()}
	return a, jsonfile.Write(j.chatPath(ref), agentChat{Agent: a})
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
	entries, err := os.ReadDir(filepath.Join(j.workspaceDir(workspaceID), "agents"))
	if err != nil {
		return nil, err
	}
	out := []Agent{}
	for _, entry := range entries {
		name := entry.Name()
		if filepath.Ext(name) != ".json" {
			continue
		}
		a, err := j.readAgent(ChatRef{workspaceID, name[:len(name)-5]})
		if err != nil {
			return nil, err
		}
		out = append(out, a.Agent)
	}
	return out, nil
}
func (j *JSON) AppendMessage(ctx context.Context, owner centerpolicy.Subject, msg ChatMessage) (ChatMessage, error) {
	if !validSubject(owner) || !validID.MatchString(msg.WorkspaceID) || !validID.MatchString(msg.AgentID) ||
		(msg.Kind != ChatUser && msg.Kind != ChatAssistant) || msg.Text == "" || len(msg.Text) > maxChatText ||
		(msg.ID != "" && !validID.MatchString(msg.ID)) || msg.Delivery != "" {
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
	ref := ChatRef{msg.WorkspaceID, msg.AgentID}
	a, err := j.readAgent(ref)
	if err != nil {
		return ChatMessage{}, err
	}
	if msg.FromAgent != "" {
		if msg.Kind != ChatUser || msg.FromAgent == msg.AgentID || msg.PeerDepth < 1 || msg.PeerDepth > 8 {
			return ChatMessage{}, ErrInvalid
		}
		if _, err := j.readAgent(ChatRef{msg.WorkspaceID, msg.FromAgent}); err != nil {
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
			return previous, nil
		}
		return ChatMessage{}, ErrConflict
	}
	msg.At = j.now().UTC()
	if msg.Kind == ChatUser {
		msg.Author = &owner
		msg.Delivery = "pending"
		if err := jsonfile.Write(j.pendingPath(ref), ref); err != nil {
			return ChatMessage{}, err
		}
	} else {
		msg.Author = nil
	}
	a.Messages = append(a.Messages, msg)
	return msg, jsonfile.Write(j.chatPath(ref), a)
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
	a, err := j.readAgent(ChatRef{workspaceID, agentID})
	if err != nil {
		return nil, err
	}
	out := a.Messages[max(0, len(a.Messages)-limit):]
	return out, nil
}
func newMessageID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func (a agentChat) nextPending() int {
	for i := a.DeliveredThrough; i < len(a.Messages); i++ {
		if a.Messages[i].Delivery == "pending" {
			return i
		}
	}
	return -1
}

type ChatReceipt struct {
	ChatRef
	WorkerID  string
	MessageID string
}
type ChatOrigin struct {
	ChatRef
	WorkerID string
	EventID  string
}

func (j *JSON) NextChatMessage(ctx context.Context, workerID string) (ChatMessage, error) {
	if !validID.MatchString(workerID) {
		return ChatMessage{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return ChatMessage{}, err
	}
	if j.state.Workers[workerID].State != WorkerActive {
		return ChatMessage{}, ErrFenced
	}
	dir, err := os.Open(filepath.Join(j.chatRoot(), "pending"))
	if err != nil {
		return ChatMessage{}, err
	}
	defer dir.Close()
	for {
		if err := ctx.Err(); err != nil {
			return ChatMessage{}, err
		}
		names, err := dir.Readdirnames(16)
		if err != nil && !errors.Is(err, io.EOF) {
			return ChatMessage{}, err
		}
		for _, name := range names {
			if filepath.Ext(name) != ".json" {
				continue
			}
			path := filepath.Join(dir.Name(), name)
			var ref ChatRef
			if err := readChat(path, &ref); err != nil {
				return ChatMessage{}, err
			}
			if !validID.MatchString(ref.WorkspaceID) || !validID.MatchString(ref.AgentID) || j.pendingPath(ref) != path {
				return ChatMessage{}, ErrUnavailable
			}
			a, err := j.readAgent(ref)
			if err != nil {
				return ChatMessage{}, err
			}
			index := a.nextPending()
			if index < 0 {
				if err := os.Remove(path); err != nil {
					return ChatMessage{}, err
				}
				continue
			}
			if a.WorkerID != "" && a.WorkerID != workerID {
				continue
			}
			if a.WorkerID == "" {
				a.WorkerID = workerID
				if err := jsonfile.Write(j.chatPath(ref), a); err != nil {
					return ChatMessage{}, err
				}
			}
			return a.Messages[index], nil
		}
		if len(names) == 0 {
			return ChatMessage{}, ErrNotFound
		}
	}
}
func (j *JSON) AcknowledgeChatMessage(ctx context.Context, q ChatReceipt) (struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	a, err := j.readAgent(q.ChatRef)
	if err != nil {
		return struct{}{}, err
	}
	if a.WorkerID == "" || a.WorkerID != q.WorkerID || j.state.Workers[q.WorkerID].State != WorkerActive {
		return struct{}{}, ErrFenced
	}
	index := a.nextPending()
	if index < 0 || a.Messages[index].ID != q.MessageID {
		for _, msg := range a.Messages[:a.DeliveredThrough] {
			if msg.ID == q.MessageID && msg.Delivery == "delivered" {
				return struct{}{}, nil
			}
		}
		return struct{}{}, ErrConflict
	}
	a.Messages[index].Delivery = "delivered"
	a.DeliveredThrough = index + 1
	if err := jsonfile.Write(j.chatPath(q.ChatRef), a); err != nil {
		return struct{}{}, err
	}
	if a.nextPending() < 0 {
		_ = os.Remove(j.pendingPath(q.ChatRef))
	}
	return struct{}{}, nil
}
func (j *JSON) ResolveAgentScope(ctx context.Context, q ChatOrigin) (JobScope, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return JobScope{}, err
	}
	a, err := j.readAgent(q.ChatRef)
	if err != nil {
		return JobScope{}, err
	}
	if a.WorkerID == "" || a.WorkerID != q.WorkerID || j.state.Workers[q.WorkerID].State != WorkerActive {
		return JobScope{}, ErrFenced
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return JobScope{}, err
	}
	for _, msg := range a.Messages {
		if msg.ID == q.EventID && msg.Kind == ChatUser {
			return JobScope{User: ws.Owner, WorkspaceID: q.WorkspaceID, AgentID: q.AgentID, PeerDepth: msg.PeerDepth}, nil
		}
	}
	return JobScope{}, ErrNotFound
}
