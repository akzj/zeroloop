package store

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
	"strings"

	"github.com/akzj/zeroloop/internal/centerpolicy"

	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/protocol"
)

const (
	maxChatText         = 8 << 10
	workspaceChatFormat = 2
)

type workspaceChat struct {
	Budget storeprotocol.Budget

	storeprotocol.Workspace
	Format           int                           `json:"format"`
	WorkerID         string                        `json:"worker_id,omitempty"`
	Agents           map[string]agentChat          `json:"agents"`
	Inbox            []storeprotocol.InboxDelivery `json:"inbox,omitempty"`
	ReceivedThrough  uint64                        `json:"received_through,omitempty"`
	UnknownJobEvents map[string]bool               `json:"unknown_job_events,omitempty"`
	JobEvents        map[string]bool               `json:"job_events,omitempty"`
}

type agentChat struct {
	HeldJobs map[string]bool `json:"held_jobs,omitempty"`
	Budget   storeprotocol.Budget

	storeprotocol.Agent
	InboxThrough uint64                      `json:"inbox_through,omitempty"`
	Messages     []storeprotocol.ChatMessage `json:"messages,omitempty"`
	ToolCalls    []storeprotocol.ToolCall    `json:"tool_calls,omitempty"`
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

func (j *JSON) pendingDir() string { return filepath.Join(j.chatRoot(), "pending") }

func (j *JSON) pendingPath(id string) string { return filepath.Join(j.pendingDir(), id+".json") }

func (j *JSON) saveWorkspace(ws workspaceChat) error {
	return jsonfile.Write(j.workspacePath(ws.ID), ws)
}

func (j *JSON) saveAgentChange(ws workspaceChat, kind event.Type, agent string) error {
	if err := j.saveWorkspace(ws); err != nil {
		return err
	}
	j.emit(event.Event{Type: kind, WorkspaceID: ws.ID, AgentID: agent})
	return nil
}

func readChat(path string, out any) error {
	if err := jsonfile.Read(path, out); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return storeprotocol.ErrNotFound
		}
		return fmt.Errorf("%w: read chat record: %v", storeprotocol.ErrUnavailable, err)
	}
	return nil
}

func (j *JSON) readWorkspace(id string) (workspaceChat, error) {
	var ws workspaceChat
	if !validID.MatchString(id) {
		return ws, storeprotocol.ErrInvalid
	}
	err := readChat(j.workspacePath(id), &ws)
	if err == nil && (ws.Format != workspaceChatFormat || ws.ID != id || ws.Agents == nil) {
		return ws, storeprotocol.ErrUnavailable
	}
	for id, a := range ws.Agents {
		if a.Lifecycle == "" {
			a.Lifecycle = storeprotocol.ActiveAgent
			ws.Agents[id] = a
		}
	}
	return ws, err
}

func (ws workspaceChat) agent(id string) (agentChat, error) {
	if !validID.MatchString(id) {
		return agentChat{}, storeprotocol.ErrInvalid
	}
	agent, ok := ws.Agents[id]
	if !ok {
		return agentChat{}, storeprotocol.ErrNotFound
	}
	return agent, nil
}

func (j *JSON) CreateWorkspace(ctx context.Context, owner centerpolicy.Subject, id string) (storeprotocol.Workspace, error) {
	if !validSubject(owner) || !validID.MatchString(id) {
		return storeprotocol.Workspace{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Workspace{}, err
	}
	if _, err := j.readWorkspace(id); err == nil {
		return storeprotocol.Workspace{}, storeprotocol.ErrConflict
	} else if !errors.Is(err, storeprotocol.ErrNotFound) {
		return storeprotocol.Workspace{}, err
	}
	ws := storeprotocol.Workspace{ID: id, Owner: owner, CreatedAt: j.now().UTC()}
	if err := jsonfile.MakeDir(j.jobNoticeDir(id)); err != nil {
		return storeprotocol.Workspace{}, err
	}
	return ws, j.saveWorkspace(workspaceChat{Workspace: ws, Format: workspaceChatFormat, Agents: make(map[string]agentChat)})
}

func (j *JSON) ListWorkspaces(ctx context.Context, owner centerpolicy.Subject) ([]storeprotocol.Workspace, error) {
	out := []storeprotocol.Workspace{}
	err := j.walkWorkspaces(ctx, owner, func(ws workspaceChat) { out = append(out, ws.Workspace) })
	return out, err
}

func (j *JSON) walkWorkspaces(ctx context.Context, owner centerpolicy.Subject, visit func(workspaceChat)) error {
	if !validSubject(owner) {
		return storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	return j.walkWorkspacesLocked(ctx, owner, visit)
}

// Caller holds j.mu across the scan and any dependent write.
func (j *JSON) walkWorkspacesLocked(ctx context.Context, owner centerpolicy.Subject, visit func(workspaceChat)) error {
	entries, err := os.ReadDir(j.workspaceDir())
	if err != nil {
		return err
	}

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		ws, err := j.readWorkspace(entry.Name()[:len(entry.Name())-5])
		if errors.Is(err, storeprotocol.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if sameSubject(ws.Owner, owner) {
			visit(ws)
		}
	}
	return nil
}

func (j *JSON) CreateAgent(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID, name string) (storeprotocol.Agent, error) {
	return j.CreateAgentWithProfile(ctx, storeprotocol.ChatAgentCreateRequest{Owner: owner, WorkspaceID: workspaceID, AgentID: agentID, Name: name})
}
func (j *JSON) CreateAgentWithProfile(ctx context.Context, q storeprotocol.ChatAgentCreateRequest) (storeprotocol.Agent, error) {
	owner, workspaceID, agentID, name := q.Owner, q.WorkspaceID, q.AgentID, q.Name
	if !validSubject(owner) || !validID.MatchString(workspaceID) || (agentID != "" && !validID.MatchString(agentID)) || !validName.MatchString(name) {
		return storeprotocol.Agent{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Agent{}, err
	}
	ws, err := j.readWorkspace(workspaceID)
	if err != nil {
		return storeprotocol.Agent{}, err
	}
	if ws.Owner != owner {
		return storeprotocol.Agent{}, storeprotocol.ErrNotFound
	}
	if q.Spawn != nil {
		return j.spawnLocked(ctx, ws, q)
	}
	if q.ChildProfile != "" {
		if _, ok := j.state.LLMProfiles[emailKey(owner)][q.ChildProfile]; !ok || q.ProfileID == "" || agentID == "user" {
			return storeprotocol.Agent{}, storeprotocol.ErrInvalid
		}
	} else if q.ShareExecutors {
		return storeprotocol.Agent{}, storeprotocol.ErrInvalid
	}
	if agentID == "" {
		agentID, err = newAgentID(name, ws.Agents)
		if err != nil {
			return storeprotocol.Agent{}, err
		}
	}
	if _, exists := ws.Agents[agentID]; exists {
		return storeprotocol.Agent{}, storeprotocol.ErrConflict
	}
	a := storeprotocol.Agent{ChildProfile: q.ChildProfile, ShareExecutors: q.ShareExecutors, Lifecycle: storeprotocol.ActiveAgent, WorkspaceID: workspaceID, ID: agentID, Name: name, CreatedAt: j.now().UTC()}
	if q.ProfileID != "" {
		p, ok := j.state.LLMProfiles[emailKey(owner)][q.ProfileID]
		if !ok {
			return storeprotocol.Agent{}, storeprotocol.ErrNotFound
		}
		a.ProfileID, a.Model = p.ID, p.Model
	} else if len(j.state.LLMProfiles[emailKey(owner)]) > 0 {
		return storeprotocol.Agent{}, storeprotocol.ErrInvalid
	}
	created := agentChat{Agent: a}
	if q.Branch != nil {
		point := *q.Branch
		source, ok := ws.Agents[point.AgentID]
		if !ok || point.MessageID == "" {
			return storeprotocol.Agent{}, storeprotocol.ErrNotFound
		}
		if source.ProfileID != a.ProfileID || source.Model != a.Model {
			return storeprotocol.Agent{}, storeprotocol.ErrConflict
		}
		// Only direct replies are branch points. Inherited replies keep their original AgentID.
		if _, ok := source.replyPrefix(point.MessageID); !ok {
			return storeprotocol.Agent{}, storeprotocol.ErrNotFound
		}
		created.Branch = &point
	}
	ws.Agents[agentID] = created
	return created.Agent, j.saveWorkspace(ws)
}

func (j *JSON) ListAgents(ctx context.Context, owner centerpolicy.Subject, workspaceID string) ([]storeprotocol.Agent, error) {
	if !validSubject(owner) {
		return nil, storeprotocol.ErrInvalid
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
		return nil, storeprotocol.ErrNotFound
	}
	out := make([]storeprotocol.Agent, 0, len(ws.Agents))
	for _, a := range ws.Agents {
		out = append(out, a.Agent)
	}
	slices.SortFunc(out, func(a, b storeprotocol.Agent) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (j *JSON) AppendMessage(ctx context.Context, owner centerpolicy.Subject, msg storeprotocol.ChatMessage) (storeprotocol.ChatMessage, error) {
	if !validSubject(owner) || !validID.MatchString(msg.WorkspaceID) || !validID.MatchString(msg.AgentID) ||
		(msg.Kind != storeprotocol.ChatUser && msg.Kind != storeprotocol.ChatAssistant && msg.Kind != storeprotocol.ChatSystem) ||
		(msg.Text == "" && msg.Images == nil) || len(msg.Text) > maxChatText ||
		(msg.ID != "" && !validID.MatchString(msg.ID)) || msg.Delivery != "" || msg.WorkspaceSeq != 0 || msg.AgentSeq != 0 {
		return storeprotocol.ChatMessage{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.ChatMessage{}, err
	}
	ws, err := j.readWorkspace(msg.WorkspaceID)
	if err != nil {
		return storeprotocol.ChatMessage{}, err
	}
	if ws.Owner != owner {
		return storeprotocol.ChatMessage{}, storeprotocol.ErrNotFound
	}
	a, err := ws.agent(msg.AgentID)
	if err != nil {
		return storeprotocol.ChatMessage{}, err
	}
	return j.appendMessageLocked(ctx, ws, a, msg)
}

func (j *JSON) appendMessageLocked(ctx context.Context, ws workspaceChat, a agentChat, msg storeprotocol.ChatMessage) (storeprotocol.ChatMessage, error) {
	owner := ws.Owner
	var err error
	// User-facing messages never enter the transcript as plaintext.
	if msg.FromAgent == "" && (msg.Kind == storeprotocol.ChatUser || msg.Kind == storeprotocol.ChatAssistant) {
		if strings.HasPrefix(msg.ID, "update:") || strings.HasPrefix(msg.ID, "task:") || strings.HasPrefix(msg.ID, "report:") || msg.ID == "" || msg.Text != "" || msg.Images == nil || !msg.Images.Valid() || msg.Images.Direction != msg.Kind {
			return storeprotocol.ChatMessage{}, storeprotocol.ErrInvalid
		}
		ref := *msg.Images
		msg.Images = &ref
	} else if msg.Images != nil {
		return storeprotocol.ChatMessage{}, storeprotocol.ErrInvalid
	}
	if msg.FromAgent != "" {
		if msg.Kind != storeprotocol.ChatUser || msg.FromAgent == msg.AgentID || msg.PeerDepth < 1 || msg.PeerDepth > 8 {
			return storeprotocol.ChatMessage{}, storeprotocol.ErrInvalid
		}
		if _, err := ws.agent(msg.FromAgent); err != nil {
			return storeprotocol.ChatMessage{}, err
		}
	} else if msg.PeerDepth != 0 {
		return storeprotocol.ChatMessage{}, storeprotocol.ErrInvalid
	}
	if msg.ID == "" {
		msg.ID, err = newMessageID()
		if err != nil {
			return storeprotocol.ChatMessage{}, err
		}
	}
	for _, previous := range a.Messages {
		if previous.ID != msg.ID {
			continue
		}
		sameImages := previous.Images == nil && msg.Images == nil || previous.Images != nil && msg.Images != nil && *previous.Images == *msg.Images
		if sameImages && previous.Kind == msg.Kind && previous.Text == msg.Text && previous.FromAgent == msg.FromAgent && previous.PeerDepth == msg.PeerDepth {
			return ws.messageStatus(previous), nil
		}
		return storeprotocol.ChatMessage{}, storeprotocol.ErrConflict
	}
	if a.Lifecycle != storeprotocol.ActiveAgent || (msg.FromAgent != "" && ws.Agents[msg.FromAgent].Lifecycle != storeprotocol.ActiveAgent) {
		return storeprotocol.ChatMessage{}, storeprotocol.ErrConflict
	}
	if msg.FromAgent != "" && !allowTeamMessage(ws, msg) {
		return storeprotocol.ChatMessage{}, storeprotocol.ErrFenced
	}
	msg.At = j.now().UTC()
	if msg.Kind == storeprotocol.ChatUser {
		if err := j.enqueueJobNotices(ctx, &ws); err != nil {
			return storeprotocol.ChatMessage{}, err
		}
		msg.Author = &owner
		msg.Delivery = "pending"
		if err := j.markWorkspacePending(ws.ID); err != nil {
			return storeprotocol.ChatMessage{}, err
		}
		event := ws.appendInbox(storeprotocol.ChatDelivery(msg))
		msg.WorkspaceSeq, msg.AgentSeq = event.WorkspaceSeq, event.AgentSeq
		a = ws.Agents[msg.AgentID]
	} else {
		msg.Author = nil
	}
	a.Messages = append(a.Messages, msg)
	ws.Agents[a.ID] = a
	if err := j.saveAgentChange(ws, event.ChatMessageCreated, msg.AgentID); err != nil {
		return msg, err
	}
	if msg.Kind == storeprotocol.ChatUser {
		j.emit(inboxAvailable(ws.ID, ws.WorkerID))
	}
	return msg, nil
}

func (j *JSON) ListMessages(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID string, limit int) ([]storeprotocol.ChatMessage, error) {
	page, err := j.MessagePage(ctx, storeprotocol.ChatMessageListRequest{Owner: owner, WorkspaceID: workspaceID, AgentID: agentID, Limit: limit})
	return page.Messages, err
}

func (j *JSON) MessagePage(ctx context.Context, q storeprotocol.ChatMessageListRequest) (storeprotocol.ChatPage, error) {
	var page storeprotocol.ChatPage
	if !validSubject(q.Owner) || q.Limit < 1 || q.Limit > 10000 {
		return page, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return page, err
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return page, err
	}
	if ws.Owner != q.Owner {
		return page, storeprotocol.ErrNotFound
	}
	a, err := ws.agent(q.AgentID)
	if err != nil {
		return page, err
	}
	a.Messages, err = ws.transcript(a)
	if err != nil {
		return page, err
	}
	// The transcript is append-only. Inbox sequences exclude assistant replies.
	if q.Anchor != "" {
		for i, m := range a.Messages {
			if m.ID == q.Anchor {
				return ws.messagePage(a, max(0, i-q.Limit/2), q.Limit), nil
			}
		}
		return page, storeprotocol.ErrNotFound
	}
	if q.Before != nil {
		end := *q.Before
		if end < 0 || end > len(a.Messages) || q.After != nil {
			return page, storeprotocol.ErrInvalid
		}
		start := max(0, end-q.Limit)
		return ws.messagePage(a, start, end-start), nil
	}
	start := max(0, len(a.Messages)-q.Limit)
	if q.After != nil {
		start = *q.After
		if start < 0 || start > len(a.Messages) {
			return page, storeprotocol.ErrConflict
		}
	}
	return ws.messagePage(a, start, q.Limit), nil
}

func (a agentChat) replyPrefix(id string) ([]storeprotocol.ChatMessage, bool) {
	for i, m := range a.Messages {
		if m.ID == id && m.Kind == storeprotocol.ChatAssistant {
			return a.Messages[:i+1], true
		}
	}
	return nil, false
}

// Only transcript readers see the inherited prefix. Job scopes, image ownership,
// inbox cursors and accounting continue to use the agent's own records.
func (ws workspaceChat) transcript(a agentChat) ([]storeprotocol.ChatMessage, error) {
	if a.Branch == nil {
		return a.Messages, nil
	}
	parts := [][]storeprotocol.ChatMessage{a.Messages}
	for a.Branch != nil {
		if len(parts) >= len(ws.Agents) {
			return nil, storeprotocol.ErrInvalid
		}
		point := a.Branch
		a = ws.Agents[point.AgentID]
		prefix, ok := a.replyPrefix(point.MessageID)
		if !ok {
			return nil, storeprotocol.ErrInvalid
		}
		parts = append(parts, prefix)
	}
	var messages []storeprotocol.ChatMessage
	for i := len(parts) - 1; i >= 0; i-- {
		messages = append(messages, parts[i]...)
	}
	return messages, nil
}

func (ws workspaceChat) messagePage(a agentChat, start, limit int) storeprotocol.ChatPage {
	var page storeprotocol.ChatPage
	page.Next = start + min(limit, len(a.Messages)-start)
	page.ReceivedThrough = ws.ReceivedThrough
	page.Messages = make([]storeprotocol.ChatMessage, 0, page.Next-start)
	for _, message := range a.Messages[start:page.Next] {
		page.Messages = append(page.Messages, ws.messageStatus(message))
	}
	return page
}

func newMessageID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func newAgentID(name string, existing map[string]agentChat) (string, error) {
	for attempt := 0; attempt < 8; attempt++ {
		var suffix [4]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return "", err
		}
		id := name + "-" + hex.EncodeToString(suffix[:])
		if _, taken := existing[id]; !taken {
			return id, nil
		}
	}
	return "", storeprotocol.ErrConflict
}

func (ws workspaceChat) messageStatus(msg storeprotocol.ChatMessage) storeprotocol.ChatMessage {
	if msg.WorkspaceSeq != 0 && msg.WorkspaceSeq <= ws.ReceivedThrough {
		msg.Delivery = "delivered"
	}
	return msg
}

func (j *JSON) ResolveAgentScope(ctx context.Context, q storeprotocol.ChatOrigin) (storeprotocol.JobScope, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.JobScope{}, err
	}
	return j.resolveAgentScope(q)
}

func (j *JSON) resolveAgentScope(q storeprotocol.ChatOrigin) (storeprotocol.JobScope, error) {
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return storeprotocol.JobScope{}, err
	}
	a, err := ws.agent(q.AgentID)
	if err != nil {
		return storeprotocol.JobScope{}, err
	}
	if a.Lifecycle != storeprotocol.ActiveAgent {
		return storeprotocol.JobScope{}, storeprotocol.ErrFenced
	}
	return j.agentScope(ws, a, q)
}

func (j *JSON) ResolveAgentOwner(ctx context.Context, ref storeprotocol.ChatRef, workerID string) (centerpolicy.Subject, error) {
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
		return centerpolicy.Subject{}, storeprotocol.ErrFenced
	}
	if _, err := ws.agent(ref.AgentID); err != nil {
		return centerpolicy.Subject{}, err
	}
	return ws.Owner, nil
}

func (j *JSON) workerOwnsWorkspace(ws workspaceChat, workerID string) bool {
	return workerID != "" && ws.WorkerID == workerID && j.state.Workers[workerID].State == storeprotocol.WorkerActive
}

func (j *JSON) agentScope(ws workspaceChat, a agentChat, q storeprotocol.ChatOrigin) (storeprotocol.JobScope, error) {
	if !j.workerOwnsWorkspace(ws, q.WorkerID) {
		return storeprotocol.JobScope{}, storeprotocol.ErrFenced
	}
	for _, msg := range a.Messages {
		if msg.ID == q.EventID && msg.Kind == storeprotocol.ChatUser {
			if q.ImageDigest != "" && (msg.Images == nil || msg.Images.Digest != q.ImageDigest) {
				return storeprotocol.JobScope{}, storeprotocol.ErrNotFound
			}
			return storeprotocol.JobScope{User: ws.Owner, WorkspaceID: q.WorkspaceID, AgentID: q.AgentID, PeerDepth: msg.PeerDepth}, nil
		}
	}
	return storeprotocol.JobScope{}, storeprotocol.ErrNotFound
}

// ResolveWorkspaceContext identifies the Worker holding this user's Agent checkpoints.
func (j *JSON) ResolveWorkspaceContext(ctx context.Context, owner centerpolicy.Subject, id string) (storeprotocol.WorkspaceContextRoute, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.WorkspaceContextRoute{}, err
	}
	ws, err := j.readWorkspace(id)
	if err != nil {
		return storeprotocol.WorkspaceContextRoute{}, err
	}
	if ws.Owner != owner {
		return storeprotocol.WorkspaceContextRoute{}, storeprotocol.ErrNotFound
	}
	if !j.workerOwnsWorkspace(ws, ws.WorkerID) {
		return storeprotocol.WorkspaceContextRoute{}, nil
	}
	route := storeprotocol.WorkspaceContextRoute{WorkerID: ws.WorkerID, Agents: make([]protocol.AgentID, 0, len(ws.Agents))}
	route.Versions = map[protocol.AgentID]uint64{}
	for id, a := range ws.Agents {
		if a.Lifecycle != storeprotocol.ActiveAgent {
			route.Inactive = append(route.Inactive, protocol.AgentID(id))
			continue
		}
		if a.LifecycleVersion != 0 {
			route.Versions[protocol.AgentID(id)] = a.LifecycleVersion
		}
		route.Agents = append(route.Agents, protocol.AgentID(id))
	}
	slices.Sort(route.Agents)
	return route, nil
}

// AccessDirectory reads only workspace owner metadata. Atomic workspace
// replacement allows each file to be read without locking out chat writers.
func (j *JSON) AccessDirectory(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.AccessDirectoryPage, error) {
	page := storeprotocol.AccessDirectoryPage{Items: []storeprotocol.AccessWorkspace{}}
	if q.Key != "" && !validID.MatchString(q.Key) {
		return page, storeprotocol.ErrInvalid
	}
	if err := j.Ready(ctx); err != nil {
		return page, err
	}
	files, err := os.ReadDir(j.workspaceDir())
	if err != nil {
		return page, err
	}
	var ids []string
	for _, f := range files {
		if !f.IsDir() && filepath.Ext(f.Name()) == ".json" {
			id := f.Name()[:len(f.Name())-5]
			if id > q.Key && validID.MatchString(id) {
				ids = append(ids, id)
			}
		}
	}
	slices.Sort(ids)
	if len(ids) > policyPageSize {
		ids = ids[:policyPageSize]
		page.Next = ids[len(ids)-1]
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		var ws struct {
			storeprotocol.Workspace
			Format int `json:"format"`
		}
		if err := readChat(j.workspacePath(id), &ws); err != nil {
			return page, err
		}
		if ws.Format != workspaceChatFormat || ws.ID != id || !validSubject(ws.Owner) {
			return page, storeprotocol.ErrUnavailable
		}
		page.Items = append(page.Items, storeprotocol.AccessWorkspace{ID: id, Owner: ws.Owner})
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	for i, row := range page.Items {
		page.Items[i].OwnerEmail = j.state.UserEmails[emailKey(row.Owner)]
	}
	return page, nil
}
