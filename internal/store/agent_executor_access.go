package store

import (
	"cmp"
	"context"
	"slices"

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
func (s snapshot) agentGrants(user centerpolicy.Subject, workspaceID, agentID string) map[executorOperation]executionGrant {
	grants := make(map[executorOperation]executionGrant)
	for _, d := range s.Policy.Delegations {
		if d.User == user && d.WorkspaceID == workspaceID {
			grants[executorOperation{d.ExecutorID, d.Operation}] = executionGrant{
				Grant:        storeprotocol.Grant{Revision: d.Revision, UserAllows: true, ExecutorAllows: true},
				configurable: true,
			}
		}
	}
	for _, g := range s.Policy.Grants {
		r := g.Request
		if r.User == user && r.WorkspaceID == workspaceID && r.AgentID == agentID {
			grants[executorOperation{r.ExecutorID, r.Operation}] = executionGrant{
				Grant: g, configurable: g.UserAllows && g.AgentAllows && g.ExecutorAllows,
			}
		}
	}
	for k, g := range grants {
		if enabled, set := s.AgentAccess[k.settingsKey(workspaceID, agentID)]; set && g.configurable {
			g.AgentAllows = enabled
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
	for k, g := range j.state.agentGrants(q.Owner, q.WorkspaceID, q.AgentID) {
		node := j.state.Executors[k.executorID]
		if g.configurable && node.State == storeprotocol.Active {
			out = append(out, storeprotocol.AgentExecutorPermission{
				ExecutorID: node.ID, ExecutorName: node.Name, Operation: k.operation, Enabled: g.allows(), PolicyRevision: g.Revision,
			})
		}
	}
	slices.SortFunc(out, func(a, b storeprotocol.AgentExecutorPermission) int {
		return cmp.Or(cmp.Compare(a.ExecutorID, b.ExecutorID), cmp.Compare(a.Operation, b.Operation))
	})
	return out, nil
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
	grant := j.state.agentGrants(q.Owner, q.WorkspaceID, q.AgentID)[k]
	if !grant.configurable || node.State != storeprotocol.Active {
		return storeprotocol.AgentExecutorPermission{}, storeprotocol.ErrFenced
	}
	if q.Expected != grant.Revision {
		return storeprotocol.AgentExecutorPermission{}, storeprotocol.ErrConflict
	}
	out := storeprotocol.AgentExecutorPermission{
		PolicyRevision: grant.Revision,
		ExecutorID:     node.ID, ExecutorName: node.Name, Operation: k.operation, Enabled: q.Enabled,
	}
	if q.Enabled == grant.allows() {
		return out, nil
	}
	next := j.state
	next.AgentAccess = cloneMap(next.AgentAccess)
	next.AgentAccess[k.settingsKey(q.WorkspaceID, q.AgentID)] = q.Enabled
	return out, j.publish(next)
}
