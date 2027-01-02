package store

import (
	"context"
	"strings"

	cp "github.com/akzj/zeroloop/internal/centerprotocol"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

// Commit the child and its first inbox entry in one workspace write. A lost
// worker ACK reuses the same delivery and cannot create a second child.
func (j *JSON) spawnLocked(ctx context.Context, ws workspaceChat, q sp.ChatAgentCreateRequest) (sp.Agent, error) {
	s := q.Spawn
	var zero sp.Agent
	if s.Origin.WorkspaceID != ws.ID || s.DeliveryID == "" || len(s.DeliveryID) > 512 || strings.TrimSpace(s.Task) == "" || len(s.Task) > maxChatText || q.Branch != nil || q.AgentID != "" || q.ChildProfile != "" || q.ShareExecutors || q.ProfileID != "" {
		return zero, sp.ErrInvalid
	}
	parent, err := ws.agent(s.Origin.AgentID)
	if err != nil || parent.ParentID != "" || parent.ChildProfile == "" || parent.Lifecycle != sp.ActiveAgent {
		return zero, sp.ErrFenced
	}
	if _, err = j.agentScope(ws, parent, s.Origin); err != nil {
		return zero, err
	}
	id := "sub-" + cp.ReplyID(ws.ID, parent.ID, "spawn", s.DeliveryID)[:24]
	mid := "task:" + cp.ReplyID(ws.ID, parent.ID, id, s.DeliveryID)
	if old, ok := ws.Agents[id]; ok {
		if old.ParentID == parent.ID && len(old.Messages) > 0 && old.Messages[0].ID == mid && old.Messages[0].Text == s.Task {
			return old.Agent, nil
		}
		return zero, sp.ErrConflict
	}
	profile, ok := j.state.LLMProfiles[emailKey(ws.Owner)][parent.ChildProfile]
	if !ok {
		return zero, sp.ErrFenced
	}
	a := agentChat{Agent: sp.Agent{ID: id, Name: q.Name, WorkspaceID: ws.ID, ParentID: parent.ID, Lifecycle: sp.ActiveAgent, CreatedAt: j.now().UTC(), ProfileID: profile.ID, Model: profile.Model}}
	ws.Agents[id] = a
	_, err = j.appendMessageLocked(ctx, ws, a, sp.ChatMessage{WorkspaceID: ws.ID, ID: mid, Kind: sp.ChatUser, AgentID: id, FromAgent: parent.ID, PeerDepth: 1, Text: s.Task})
	return a.Agent, err
}

func canAssign(parent, child agentChat) bool {
	return parent.ID != "" && parent.ChildProfile != "" && parent.ParentID == "" && child.ParentID == parent.ID && child.ProfileID == parent.ChildProfile
}

func allowTeamMessage(ws workspaceChat, msg sp.ChatMessage) bool {
	from, to := ws.Agents[msg.FromAgent], ws.Agents[msg.AgentID]
	switch {
	case strings.HasPrefix(msg.ID, "task:"):
		return canAssign(from, to)
	case strings.HasPrefix(msg.ID, "update:"):
		return canAssign(to, from)
	case strings.HasPrefix(msg.ID, "report:"):
		return from.ParentID == to.ID && to.ChildProfile != "" && to.ParentID == ""
	default:
		return false
	}
}
