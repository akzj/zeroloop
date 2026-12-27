package store

import (
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Older snapshots allowed registered tasks. Remove those permissions rather
// than converting them to Shell. Keep issued and historical jobs intact.
func (j *JSON) retireRegisteredTasks() error {
	next := j.state
	p := &next.Policy
	before := len(p.Grants) + len(p.Delegations)
	p.Grants = slices.DeleteFunc(slices.Clone(p.Grants), func(g storeprotocol.Grant) bool { return g.Request.Operation == "task" })
	p.Delegations = slices.DeleteFunc(slices.Clone(p.Delegations), func(d storeprotocol.ExecutorDelegation) bool { return d.Operation == "task" })
	changed := before != len(p.Grants)+len(p.Delegations)
	if changed {
		if p.Revision == ^uint64(0) {
			return storeprotocol.ErrInvalid
		}
		p.Revision++
	}
	next.AgentAccess = cloneMap(next.AgentAccess)
	next.AccessExpiry = cloneMap(next.AccessExpiry)
	for key := range next.AgentAccess {
		if strings.HasSuffix(key, "/task") {
			delete(next.AgentAccess, key)
			changed = true
		}
	}
	for key := range next.AccessExpiry {
		if strings.HasSuffix(key, "/task") {
			delete(next.AccessExpiry, key)
			changed = true
		}
	}
	var changes []event.Event
	for _, job := range next.Jobs {
		if job.State == storeprotocol.Pending && job.Spec.Authorization.Operation == "task" {
			changes = cancelQueued(&next, job, changes)
		}
	}
	if !changed && len(changes) == 0 {
		return nil
	}
	return j.publish(next, changes...)
}
