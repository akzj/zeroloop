package store

import (
	"bytes"
	"context"
	"time"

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
		grant := j.agentGrants(auth.User, auth.WorkspaceID, auth.AgentID)[executorOperation{auth.ExecutorID, auth.Operation}]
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
	if job.Spec.TimeoutSec > 0 {
		job.Deadline = now.Add(time.Minute)
	}
	job.StartBy = now.Add(centerprotocol.ExecutorStartWindow)
	job, err = j.writeJob(job)
	if err != nil {
		return storeprotocol.PreparedDispatch{}, err
	}
	return storeprotocol.PreparedDispatch{
		Job: job, Signed: bytes.Clone(j.state.Envelopes[job.Spec.ID]), Sealed: sealed,
	}, nil
}

// Heartbeat extends a live dispatch, never a retired or expired attempt.
func (j *JSON) Heartbeat(ctx context.Context, q storeprotocol.DispatchRequest) (struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, err := j.forSession(ctx, q.Session, q.JobID, q.DispatchID)
	if err != nil {
		return struct{}{}, err
	}
	now := j.now().UTC()
	if job.IssuedTo != q.Session || job.DispatchID != q.DispatchID || job.State != storeprotocol.Accepted || deadlinePassed(job, now) {
		return struct{}{}, storeprotocol.ErrFenced
	}
	if job.Spec.TimeoutSec == 0 {
		return struct{}{}, nil
	}
	limit := job.StartBy.Add(time.Duration(job.Spec.TimeoutSec)*time.Second + time.Minute)
	until := now.Add(time.Minute)
	if until.After(limit) {
		until = limit
	}
	if until.After(job.Deadline) {
		job.Deadline = until
		_, err = j.writeJob(job)
	}
	return struct{}{}, err
}
