package store

import "github.com/akzj/zeroloop/internal/storeprotocol"

// This derived index is updated synchronously at commit, never via the lossy bus.
func (j *JSON) rebuildActive() {
	j.unresolved = make(map[storeprotocol.JobScope]map[string]struct{})
	j.active = make(map[string]map[string]struct{})
	for _, job := range j.state.Jobs {
		j.indexJob(job)
	}
}

func (j *JSON) indexJob(job storeprotocol.Job) {
	executor, id := job.Spec.ExecutorID, job.Spec.ID
	// Owner views include uncertain jobs, which must never re-enter the dispatch index.
	auth := job.Spec.Authorization
	scope := storeprotocol.JobScope{User: auth.User, WorkspaceID: auth.WorkspaceID, AgentID: auth.AgentID}
	ids := j.unresolved[scope]
	if activeJob(job) || job.State == storeprotocol.ResultUnknown {
		if ids == nil {
			ids = make(map[string]struct{})
			j.unresolved[scope] = ids
		}
		ids[id] = struct{}{}
	} else if ids != nil {
		delete(ids, id)
		if len(ids) == 0 {
			delete(j.unresolved, scope)
		}
	}
	group := j.active[executor]
	switch job.State {
	case storeprotocol.Pending, storeprotocol.Claimed, storeprotocol.Accepted:
		if group == nil {
			group = make(map[string]struct{})
			j.active[executor] = group
		}
		group[id] = struct{}{}
	default:
		delete(group, id)
		if len(group) == 0 {
			delete(j.active, executor)
		}
	}
}
