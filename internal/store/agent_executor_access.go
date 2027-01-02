package store

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type executorOperation struct {
	executorID string
	operation  string
}

// IDs cannot contain slashes, so every Workspace/Agent/Executor/operation has a distinct key.
func (k executorOperation) settingsKey(workspaceID, agentID string) string {
	return workspaceID + "/" + agentID + "/" + k.executorID + "/" + k.operation
}

type executionGrant struct {
	storeprotocol.Grant
	configurable  bool
	inheritedFrom string
	userExpiry    time.Time
}

func (g executionGrant) allows() bool {
	return g.UserAllows && g.AgentAllows && g.ExecutorAllows
}

// A fresh parent ID prevents old opt-ins from resurfacing after re-grant.
func grantPrefix(id uint64) string { return "user/" + strconv.FormatUint(id, 10) + "/" }
func (g executionGrant) key(k executorOperation, ws, agent string) string {
	return grantPrefix(g.ID) + k.settingsKey(ws, agent)
}

func (d snapshot) hasUserAccess(user centerpolicy.Subject, executor string, now time.Time) bool {
	for _, v := range d.Policy.Delegations {
		if v.User == user && v.WorkspaceID == "" && v.ExecutorID == executor && v.Operation == centerpolicy.OperationShell && (v.ExpiresAt.IsZero() || now.Before(v.ExpiresAt)) {
			return true
		}
	}
	return false
}

// Resolve only live, explicitly shared leases. A local grant or denial
// always takes precedence. No permission is copied at spawn time.
func (j *JSON) sharedParent(user centerpolicy.Subject, workspace, agent string) string {
	if !strings.HasPrefix(agent, "sub-") {
		return ""
	}
	ws, err := j.readWorkspace(workspace)
	if err != nil || ws.Owner != user {
		return ""
	}
	a := ws.Agents[agent]
	p := ws.Agents[a.ParentID]
	if a.ParentID != "" && p.ShareExecutors && p.ChildProfile == a.ProfileID && p.ChildProfile != "" && p.Lifecycle == storeprotocol.ActiveAgent && a.Lifecycle == storeprotocol.ActiveAgent {
		return p.ID
	}
	return ""
}

func (g executionGrant) effectiveKey(k executorOperation, ws, agent string) string {
	if g.inheritedFrom != "" {
		agent = g.inheritedFrom
	}
	return g.key(k, ws, agent)
}

func (j *JSON) agentGrants(user centerpolicy.Subject, workspaceID, agentID string) map[executorOperation]executionGrant {
	s, now := j.state, j.now()
	parent := j.sharedParent(user, workspaceID, agentID)
	grants := make(map[executorOperation]executionGrant)
	for _, d := range s.Policy.Delegations {
		if d.User != user || d.Operation != centerpolicy.OperationShell || d.WorkspaceID != "" || (!d.ExpiresAt.IsZero() && !now.Before(d.ExpiresAt)) {
			continue
		}
		k := executorOperation{d.ExecutorID, d.Operation}
		g := executionGrant{Grant: storeprotocol.Grant{ID: d.ID, Revision: d.Revision, UserAllows: true, ExecutorAllows: true}, configurable: true, userExpiry: d.ExpiresAt}
		key := g.key(k, workspaceID, agentID)
		if _, set := s.AgentAccess[key]; !set && parent != "" {
			g.inheritedFrom = parent
			key = g.effectiveKey(k, workspaceID, agentID)
		}
		if enabled, set := s.AgentAccess[key]; set {
			end := s.AccessExpiry[key]
			g.AgentAllows = enabled && end.IsZero() || now.Before(end)
		}
		grants[k] = g
	}
	return grants
}

func (j *JSON) checkAgentExecutorAccess(q storeprotocol.AgentExecutorAccessRequest, enable bool) error {
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return err
	}
	if ws.Owner != q.Owner {
		return storeprotocol.ErrNotFound
	}
	a, err := ws.agent(q.AgentID)
	if err == nil && enable && a.Lifecycle != storeprotocol.ActiveAgent {
		return storeprotocol.ErrConflict
	}
	return err
}

func (j *JSON) AgentExecutorAccess(ctx context.Context, q storeprotocol.AgentExecutorAccessRequest) ([]storeprotocol.AgentExecutorPermission, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	if err := j.checkAgentExecutorAccess(q, false); err != nil {
		return nil, err
	}
	out := []storeprotocol.AgentExecutorPermission{}
	for k, g := range j.agentGrants(q.Owner, q.WorkspaceID, q.AgentID) {
		node := j.state.Executors[k.executorID]
		if g.configurable && node.State == storeprotocol.Active {
			out = append(out, j.permission(q, k, g))
		}
	}
	slices.SortFunc(out, func(a, b storeprotocol.AgentExecutorPermission) int {
		return cmp.Or(cmp.Compare(a.ExecutorID, b.ExecutorID), cmp.Compare(a.Operation, b.Operation))
	})
	return out, nil
}

func (j *JSON) permission(q storeprotocol.AgentExecutorAccessRequest, k executorOperation, g executionGrant) storeprotocol.AgentExecutorPermission {
	node := j.state.Executors[k.executorID]
	profile := j.state.ExecutorProfiles[k.executorID]
	session := j.state.Sessions[k.executorID]
	return storeprotocol.AgentExecutorPermission{ExecutorID: node.ID, ExecutorName: node.Name, Operation: k.operation, Enabled: g.allows(), PolicyRevision: g.Revision,
		Online: session.Epoch != 0 && !session.Closed, Environment: profile.Environment, Purpose: profile.Purpose, UserExpiresAt: g.userExpiry, ExpiresAt: j.state.AccessExpiry[g.effectiveKey(k, q.WorkspaceID, q.AgentID)]}
}

func (j *JSON) SetAgentExecutorAccess(ctx context.Context, q storeprotocol.AgentExecutorAccessUpdate) (storeprotocol.AgentExecutorPermission, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.AgentExecutorPermission{}, err
	}
	if err := j.checkAgentExecutorAccess(q.AgentExecutorAccessRequest, q.Enabled); err != nil {
		return storeprotocol.AgentExecutorPermission{}, err
	}
	k := executorOperation{q.ExecutorID, q.Operation}
	node := j.state.Executors[k.executorID]
	grants := j.agentGrants(q.Owner, q.WorkspaceID, q.AgentID)
	grant := grants[k]
	if !grant.configurable || node.State != storeprotocol.Active {
		return storeprotocol.AgentExecutorPermission{}, storeprotocol.ErrFenced
	}
	if q.Expected != grant.Revision {
		return storeprotocol.AgentExecutorPermission{}, storeprotocol.ErrConflict
	}
	if q.RevokeAll && q.Enabled || q.DurationMinutes != 0 && (!q.Enabled || q.DurationMinutes != 15 && q.DurationMinutes != 30 && q.DurationMinutes != 60) {
		return storeprotocol.AgentExecutorPermission{}, storeprotocol.ErrInvalid
	}
	now := j.now().UTC()
	next := j.state
	next.AgentAccess = cloneMap(next.AgentAccess)
	next.AccessExpiry = cloneMap(next.AccessExpiry)
	for op, g := range grants {
		if op.executorID != q.ExecutorID || !g.configurable || (!q.RevokeAll && op != k) {
			continue
		}
		key := g.key(op, q.WorkspaceID, q.AgentID)
		// A temporary lease must not become permanent if its deadline is missing.
		next.AgentAccess[key] = q.Enabled && q.DurationMinutes == 0
		delete(next.AccessExpiry, key)
		if q.DurationMinutes > 0 {
			start := now
			if old := j.state.AccessExpiry[key]; old.After(now) {
				start = old
			}
			next.AccessExpiry[key] = start.Add(time.Duration(q.DurationMinutes) * time.Minute)
		}
		if q.Enabled && !g.userExpiry.IsZero() && (q.DurationMinutes == 0 || next.AccessExpiry[key].After(g.userExpiry)) {
			next.AgentAccess[key] = false
			next.AccessExpiry[key] = g.userExpiry
		}
	}
	// A renewal after a lapse must never resurrect jobs from the previous lease.
	var changes []event.Event
	for id := range j.active[q.ExecutorID] {
		job := j.state.Jobs[id]
		auth := job.Spec.Authorization
		if job.State != storeprotocol.Pending || auth.User != q.Owner || auth.WorkspaceID != q.WorkspaceID || (auth.AgentID != q.AgentID && j.sharedParent(auth.User, auth.WorkspaceID, auth.AgentID) != q.AgentID) || (!q.RevokeAll && auth.Operation != q.Operation) {
			continue
		}
		if auth.AgentID != q.AgentID {
			if _, local := j.state.AgentAccess[grant.key(k, auth.WorkspaceID, auth.AgentID)]; local {
				continue
			}
		}
		if !q.Enabled || j.expiredAccess(auth, now) {
			changes = cancelQueued(&next, job, changes)
		}
	}
	if err := j.publish(next, changes...); err != nil {
		return storeprotocol.AgentExecutorPermission{}, err
	}
	grant.inheritedFrom = ""
	grant.AgentAllows = q.Enabled
	return j.permission(q.AgentExecutorAccessRequest, k, grant), nil
}

func (j *JSON) expiredAccess(auth centerpolicy.Request, now time.Time) bool {
	s := j.state
	for _, d := range s.Policy.Delegations {
		if d.WorkspaceID != "" || d.User != auth.User || d.ExecutorID != auth.ExecutorID || d.Operation != auth.Operation {
			continue
		}
		key := grantPrefix(d.ID) + executorOperation{auth.ExecutorID, auth.Operation}.settingsKey(auth.WorkspaceID, auth.AgentID)
		if _, local := s.AgentAccess[key]; !local {
			if parent := j.sharedParent(auth.User, auth.WorkspaceID, auth.AgentID); parent != "" {
				key = grantPrefix(d.ID) + executorOperation{auth.ExecutorID, auth.Operation}.settingsKey(auth.WorkspaceID, parent)
			}
		}
		end := s.AccessExpiry[key]
		return (!d.ExpiresAt.IsZero() && !now.Before(d.ExpiresAt)) || (!end.IsZero() && !now.Before(end)) || (!s.AgentAccess[key] && end.IsZero())
	}
	return true
}

func cancelQueued(next *snapshot, job storeprotocol.Job, changes []event.Event) []event.Event {
	if len(changes) == 0 {
		next.Jobs = cloneMap(next.Jobs)
	}
	job.CancelRequested = true
	job.State = storeprotocol.Cancelled
	next.Jobs[job.Spec.ID] = job
	return append(changes, jobChange(job, event.JobStateChanged), jobChange(job, event.JobCancelRequested))
}
