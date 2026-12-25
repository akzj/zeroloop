package store

import (
	"bytes"
	"context"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// PrepareDispatch is the authorization point for a pushed job. The snapshot
// used to select and authorize the job also supplies its immutable contents.
func (j *JSON) PrepareDispatch(ctx context.Context, q storeprotocol.DispatchRequest) (storeprotocol.PreparedDispatch, error) {
	if !validID.MatchString(q.DispatchID) || q.JobID != "" || q.Result != (storeprotocol.Result{}) {
		return storeprotocol.PreparedDispatch{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.checkSession(ctx, q.Session); err != nil {
		return storeprotocol.PreparedDispatch{}, err
	}

	var job storeprotocol.Job
	for id := range j.active[q.Session.ExecutorID] {
		candidate := j.state.Jobs[id]
		if candidate.Spec.ExecutorID != q.Session.ExecutorID || candidate.State != storeprotocol.Pending || candidate.CancelRequested ||
			job.Spec.ID != "" && id >= job.Spec.ID {
			continue
		}
		auth := candidate.Spec.Authorization
		grant := j.state.agentGrants(auth.User, auth.WorkspaceID, auth.AgentID)[executorOperation{auth.ExecutorID, auth.Operation}]
		if !grant.allows() || len(j.state.Envelopes[id]) == 0 {
			continue
		}
		if candidate.Spec.WorkerID != "" {
			ws, err := j.readWorkspace(auth.WorkspaceID)
			if err != nil || ws.Owner != auth.User || !j.workerOwnsWorkspace(ws, candidate.Spec.WorkerID) {
				continue
			}
		}
		job = candidate
	}
	if job.Spec.ID == "" {
		return storeprotocol.PreparedDispatch{}, storeprotocol.ErrNotFound
	}
	content, ok := j.state.Sealed[job.Spec.ContentRef]
	if !ok {
		return storeprotocol.PreparedDispatch{}, storeprotocol.ErrUnavailable
	}
	sealed, err := storeprotocol.EncodeSealed(content)
	if err != nil {
		return storeprotocol.PreparedDispatch{}, err
	}
	now := j.now().UTC()
	job.State, job.IssuedTo, job.DispatchID = storeprotocol.Claimed, q.Session, q.DispatchID
	job.Deadline = now.Add(resultTimeout)
	job.StartBy = now.Add(centerprotocol.ExecutorStartWindow)
	job, err = j.writeJob(job)
	if err != nil {
		return storeprotocol.PreparedDispatch{}, err
	}
	return storeprotocol.PreparedDispatch{
		Job: job, Signed: bytes.Clone(j.state.Envelopes[job.Spec.ID]), Sealed: sealed,
	}, nil
}
