package store

import "github.com/akzj/zeroloop/internal/storeprotocol"

// This derived index is updated synchronously at commit, never via the lossy bus.
func (j *JSON) rebuildActive() {
	j.active = make(map[string]map[string]struct{})
	for _, job := range j.state.Jobs {
		j.indexJob(job)
	}
}

func (j *JSON) indexJob(job storeprotocol.Job) {
	executor, id := job.Spec.ExecutorID, job.Spec.ID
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
