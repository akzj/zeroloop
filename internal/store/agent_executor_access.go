package store

import (
	"cmp"
	"context"
	"github.com/akzj/zeroloop/internal/event"
	"slices"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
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
	configurable bool
}

func (g executionGrant) allows() bool {
	return g.UserAllows && g.AgentAllows && g.ExecutorAllows
}

// Direct grants provide the existing default. A delegation provides an
// opt-in, and a direct denial takes precedence over a delegation.
func (j *JSON) agentGrants(user centerpolicy.Subject, workspaceID, agentID string) map[executorOperation]executionGrant {
	s, now := j.state, j.now()
	grants := make(map[executorOperation]executionGrant)
	for _, d := range s.Policy.Delegations {
		if d.Operation == centerpolicy.OperationShell && d.User == user && d.WorkspaceID == workspaceID {
			grants[executorOperation{d.ExecutorID, d.Operation}] = executionGrant{
				Grant:        storeprotocol.Grant{Revision: d.Revision, UserAllows: true, ExecutorAllows: true},
				configurable: true,
			}
		}
	}
	for _, g := range s.Policy.Grants {
		r := g.Request
		if r.Operation == centerpolicy.OperationShell && r.User == user && r.WorkspaceID == workspaceID && r.AgentID == agentID {
			grants[executorOperation{r.ExecutorID, r.Operation}] = executionGrant{
				Grant: g, configurable: g.UserAllows && g.AgentAllows && g.ExecutorAllows,
			}
		}
	}
	for k, g := range grants {
		key := k.settingsKey(workspaceID, agentID)
		if enabled, set := s.AgentAccess[key]; set && g.configurable {
			expiry := s.AccessExpiry[key]
			g.AgentAllows = enabled
			if !expiry.IsZero() {
				g.AgentAllows = now.Before(expiry)
			}
			grants[k] = g
		}
	}
	return grants
}

func (j *JSON) checkAgentExecutorAccess(q storeprotocol.AgentExecutorAccessRequest) error {
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return err
	}
	if ws.Owner != q.Owner {
		return storeprotocol.ErrNotFound
	}
	_, err = ws.agent(q.AgentID)
	return err
}

func (j *JSON) AgentExecutorAccess(ctx context.Context, q storeprotocol.AgentExecutorAccessRequest) ([]storeprotocol.AgentExecutorPermission, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	if err := j.checkAgentExecutorAccess(q); err != nil {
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
		Online: session.Epoch != 0 && !session.Closed, Environment: profile.Environment, Purpose: profile.Purpose, ExpiresAt: j.state.AccessExpiry[k.settingsKey(q.WorkspaceID, q.AgentID)]}
}

func (j *JSON) SetAgentExecutorAccess(ctx context.Context, q storeprotocol.AgentExecutorAccessUpdate) (storeprotocol.AgentExecutorPermission, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.AgentExecutorPermission{}, err
	}
	if err := j.checkAgentExecutorAccess(q.AgentExecutorAccessRequest); err != nil {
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
		key := op.settingsKey(q.WorkspaceID, q.AgentID)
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
	}
	// A renewal after a lapse must never resurrect jobs from the previous lease.
	var changes []event.Event
	for id := range j.active[q.ExecutorID] {
		job := j.state.Jobs[id]
		auth := job.Spec.Authorization
		if job.State != storeprotocol.Pending || auth.User != q.Owner || auth.WorkspaceID != q.WorkspaceID || auth.AgentID != q.AgentID || (!q.RevokeAll && auth.Operation != q.Operation) {
			continue
		}
		if !q.Enabled || expiredAccess(j.state, auth, now) {
			changes = cancelQueued(&next, job, changes)
		}
	}
	if err := j.publish(next, changes...); err != nil {
		return storeprotocol.AgentExecutorPermission{}, err
	}
	grant.AgentAllows = q.Enabled
	return j.permission(q.AgentExecutorAccessRequest, k, grant), nil
}

func expiredAccess(s snapshot, auth centerpolicy.Request, now time.Time) bool {
	key := executorOperation{auth.ExecutorID, auth.Operation}.settingsKey(auth.WorkspaceID, auth.AgentID)
	end := s.AccessExpiry[key]
	return !end.IsZero() && !now.Before(end)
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
