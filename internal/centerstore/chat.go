package centerstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

const (
	maxChatText    = 32 << 10
	maxMessages    = 10000
	maxWorkspaces  = 1000
	maxAgentsPerWS = 100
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
	ID          string                `json:"id"`
	WorkspaceID string                `json:"workspace_id"`
	AgentID     string                `json:"agent_id"`
	Kind        ChatKind              `json:"kind"`
	Text        string                `json:"text"`
	At          time.Time             `json:"at"`
	Author      *centerpolicy.Subject `json:"author,omitempty"`
	FromAgent   string                `json:"from_agent,omitempty"`
	PeerState   string                `json:"peer_state,omitempty"`
	PeerDepth   int                   `json:"peer_depth,omitempty"`
	PeerClaimAt time.Time             `json:"peer_claim_at,omitzero"`
}

// Chat is product conversation state. Ownership is enforced inside the Store:
// only the workspace owner may mutate or list its agents and messages.
// This is independent of Executor Job dispatch.
type Chat interface {
	CreateWorkspace(ctx context.Context, owner centerpolicy.Subject, id string) (Workspace, error)
	ListWorkspaces(ctx context.Context, owner centerpolicy.Subject) ([]Workspace, error)
	CreateAgent(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID, name string) (Agent, error)
	ListAgents(ctx context.Context, owner centerpolicy.Subject, workspaceID string) ([]Agent, error)
	AppendMessage(ctx context.Context, owner centerpolicy.Subject, msg ChatMessage) (ChatMessage, error)
	ListMessages(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID string, limit int) ([]ChatMessage, error)
}

var _ Chat = (*JSON)(nil)

func validSubject(s centerpolicy.Subject) bool {
	return s.Issuer != "" && s.ID != "" && len(s.Issuer) <= 2048 && len(s.ID) <= 255
}

func sameSubject(a, b centerpolicy.Subject) bool {
	return a.Issuer == b.Issuer && a.ID == b.ID
}

func agentKey(workspaceID, agentID string) string {
	return workspaceID + "/" + agentID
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
	if len(j.state.Workspaces) >= maxWorkspaces {
		return Workspace{}, ErrInvalid
	}
	if _, exists := j.state.Workspaces[id]; exists {
		return Workspace{}, ErrConflict
	}
	ws := Workspace{ID: id, Owner: owner, CreatedAt: j.now().UTC()}
	next := j.state
	next.Workspaces = cloneWorkspaces(next.Workspaces)
	next.Workspaces[id] = ws
	if err := j.publish(next); err != nil {
		return Workspace{}, err
	}
	return ws, nil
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
	out := make([]Workspace, 0)
	for _, ws := range j.state.Workspaces {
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
	ws, ok := j.state.Workspaces[workspaceID]
	if !ok || !sameSubject(ws.Owner, owner) {
		return Agent{}, ErrNotFound
	}
	key := agentKey(workspaceID, agentID)
	if _, exists := j.state.Agents[key]; exists {
		return Agent{}, ErrConflict
	}
	count := 0
	for k := range j.state.Agents {
		if len(k) > len(workspaceID) && k[:len(workspaceID)] == workspaceID && k[len(workspaceID)] == '/' {
			count++
		}
	}
	if count >= maxAgentsPerWS {
		return Agent{}, ErrInvalid
	}
	agent := Agent{WorkspaceID: workspaceID, ID: agentID, Name: name, CreatedAt: j.now().UTC()}
	next := j.state
	next.Agents = cloneAgents(next.Agents)
	next.Agents[key] = agent
	if err := j.publish(next); err != nil {
		return Agent{}, err
	}
	return agent, nil
}

func (j *JSON) ListAgents(ctx context.Context, owner centerpolicy.Subject, workspaceID string) ([]Agent, error) {
	if !validSubject(owner) || !validID.MatchString(workspaceID) {
		return nil, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	ws, ok := j.state.Workspaces[workspaceID]
	if !ok || !sameSubject(ws.Owner, owner) {
		return nil, ErrNotFound
	}
	out := make([]Agent, 0)
	prefix := workspaceID + "/"
	for key, agent := range j.state.Agents {
		if len(key) >= len(prefix) && key[:len(prefix)] == prefix {
			out = append(out, agent)
		}
	}
	return out, nil
}

func (j *JSON) AppendMessage(ctx context.Context, owner centerpolicy.Subject, msg ChatMessage) (ChatMessage, error) {
	if !validSubject(owner) || !validID.MatchString(msg.WorkspaceID) || !validID.MatchString(msg.AgentID) {
		return ChatMessage{}, ErrInvalid
	}
	if msg.Kind != ChatUser && msg.Kind != ChatAssistant {
		return ChatMessage{}, ErrInvalid
	}
	if msg.Text == "" || len(msg.Text) > maxChatText {
		return ChatMessage{}, ErrInvalid
	}
	if msg.ID != "" && !validID.MatchString(msg.ID) {
		return ChatMessage{}, ErrInvalid
	}
	if msg.FromAgent != "" {
		if msg.Kind != ChatUser || !validID.MatchString(msg.FromAgent) || msg.FromAgent == msg.AgentID || msg.PeerDepth < 1 || msg.PeerDepth > 8 {
			return ChatMessage{}, ErrInvalid
		}
		msg.PeerState, msg.PeerClaimAt = "pending", time.Time{}
	} else if msg.PeerState != "" || msg.PeerDepth != 0 || !msg.PeerClaimAt.IsZero() {
		return ChatMessage{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return ChatMessage{}, err
	}
	ws, ok := j.state.Workspaces[msg.WorkspaceID]
	if !ok || !sameSubject(ws.Owner, owner) {
		return ChatMessage{}, ErrNotFound
	}
	key := agentKey(msg.WorkspaceID, msg.AgentID)
	if _, ok := j.state.Agents[key]; !ok {
		return ChatMessage{}, ErrNotFound
	}
	if msg.FromAgent != "" {
		if _, ok := j.state.Agents[agentKey(msg.WorkspaceID, msg.FromAgent)]; !ok {
			return ChatMessage{}, ErrNotFound
		}
	}
	hist := j.state.Messages[key]
	if len(hist) >= maxMessages {
		return ChatMessage{}, ErrInvalid
	}
	if msg.ID == "" {
		id, err := newMessageID()
		if err != nil {
			return ChatMessage{}, ErrUnavailable
		}
		msg.ID = id
	}
	for _, existing := range hist {
		if existing.ID == msg.ID {
			if existing.Kind == msg.Kind && existing.Text == msg.Text && existing.FromAgent == msg.FromAgent {
				return existing, nil
			}
			return ChatMessage{}, ErrConflict
		}
	}
	msg.At = j.now().UTC()
	if msg.Kind == ChatUser {
		author := owner
		msg.Author = &author
	} else {
		msg.Author = nil
	}
	next := j.state
	next.Messages = cloneMessages(next.Messages)
	next.Messages[key] = append(append([]ChatMessage(nil), hist...), msg)
	if err := j.publish(next); err != nil {
		return ChatMessage{}, err
	}
	return msg, nil
}

func (j *JSON) ListMessages(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID string, limit int) ([]ChatMessage, error) {
	if !validSubject(owner) || !validID.MatchString(workspaceID) || !validID.MatchString(agentID) {
		return nil, ErrInvalid
	}
	if limit < 1 || limit > maxMessages {
		return nil, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	ws, ok := j.state.Workspaces[workspaceID]
	if !ok || !sameSubject(ws.Owner, owner) {
		return nil, ErrNotFound
	}
	key := agentKey(workspaceID, agentID)
	if _, ok := j.state.Agents[key]; !ok {
		return nil, ErrNotFound
	}
	hist := j.state.Messages[key]
	if len(hist) > limit {
		hist = hist[len(hist)-limit:]
	}
	return append([]ChatMessage(nil), hist...), nil
}

func newMessageID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func cloneWorkspaces(in map[string]Workspace) map[string]Workspace {
	out := make(map[string]Workspace, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneAgents(in map[string]Agent) map[string]Agent {
	out := make(map[string]Agent, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneMessages(in map[string][]ChatMessage) map[string][]ChatMessage {
	out := make(map[string][]ChatMessage, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (s snapshot) validChat() bool {
	if len(s.Workspaces) > maxWorkspaces {
		return false
	}
	for id, ws := range s.Workspaces {
		if id != ws.ID || !validID.MatchString(id) || !validSubject(ws.Owner) || ws.CreatedAt.IsZero() {
			return false
		}
	}
	agentsPerWS := map[string]int{}
	for key, agent := range s.Agents {
		if agentKey(agent.WorkspaceID, agent.ID) != key || !validID.MatchString(agent.WorkspaceID) ||
			!validID.MatchString(agent.ID) || !validName.MatchString(agent.Name) || agent.CreatedAt.IsZero() {
			return false
		}
		if _, ok := s.Workspaces[agent.WorkspaceID]; !ok {
			return false
		}
		agentsPerWS[agent.WorkspaceID]++
		if agentsPerWS[agent.WorkspaceID] > maxAgentsPerWS {
			return false
		}
	}
	for key, hist := range s.Messages {
		if len(hist) > maxMessages {
			return false
		}
		if _, ok := s.Agents[key]; !ok {
			return false
		}
		seen := map[string]bool{}
		var prev time.Time
		for _, m := range hist {
			if agentKey(m.WorkspaceID, m.AgentID) != key || !validID.MatchString(m.ID) || seen[m.ID] ||
				(m.Kind != ChatUser && m.Kind != ChatAssistant) || m.Text == "" || len(m.Text) > maxChatText ||
				m.At.IsZero() || (!prev.IsZero() && m.At.Before(prev)) {
				return false
			}
			if m.Kind == ChatUser && (m.Author == nil || !validSubject(*m.Author)) {
				return false
			}
			if m.Kind == ChatAssistant && m.Author != nil {
				return false
			}
			if m.FromAgent == "" {
				if m.PeerState != "" || m.PeerDepth != 0 || !m.PeerClaimAt.IsZero() {
					return false
				}
			} else {
				if _, ok := s.Agents[agentKey(m.WorkspaceID, m.FromAgent)]; !ok || m.Kind != ChatUser ||
					m.FromAgent == m.AgentID || m.PeerDepth < 1 || m.PeerDepth > 8 {
					return false
				}
				switch m.PeerState {
				case "pending", "claimed", "delivered", "failed", "unknown":
				default:
					return false
				}
			}
			seen[m.ID] = true
			prev = m.At
		}
	}
	return true
}
