package store

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Refuse to offer stale pending work after a disconnect or certificate
// rotation. Only the Executor verifies the signature at execution time.
// Legacy fixtures without an expiry still go through that verification.
func (j *JSON) signatureExpired(id string, now time.Time) bool {
	var meta struct {
		Expiry time.Time `json:"expires_at"`
	}
	return json.Unmarshal(j.state.Envelopes[id], &meta) == nil && !meta.Expiry.IsZero() && !now.Before(meta.Expiry)
}

type availableCapacity struct {
	commands, files int
	split           bool
}

func (c availableCapacity) full(file bool) bool {
	if c.split && file {
		return c.files <= 0
	}
	return c.commands <= 0
}

// Admission reserves capacity for pending work too. Claiming only counts
// in-flight offers so an admitted job can take its own reserved slot.
func (j *JSON) availableSlots(executor string, slots int, includePending bool) availableCapacity {
	c := availableCapacity{commands: slots}
	if slots == centerprotocol.ExecutorCombinedSlots {
		c = availableCapacity{commands: centerprotocol.ExecutorSlots, files: centerprotocol.ExecutorFileSlots, split: true}
	}
	for id := range j.active[executor] {
		job := j.state.Jobs[id]
		if !includePending && job.State == storeprotocol.Pending {
			continue
		}
		if c.split && job.Spec.FileOperation {
			c.files--
		} else {
			c.commands--
		}
	}
	return c
}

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

	// Only a fenced, authenticated session may advertise dispatch capacity.
	if q.Slots != 0 {
		if q.Slots < 1 || (q.Slots > centerprotocol.ExecutorSlots && q.Slots != centerprotocol.ExecutorCombinedSlots) {
			return storeprotocol.PreparedDispatch{}, storeprotocol.ErrInvalid
		}
		if j.dispatchSlots == nil {
			j.dispatchSlots = make(map[string]int)
		}
		j.dispatchSlots[q.Session.ExecutorID] = q.Slots
	}

	capacity := j.availableSlots(q.Session.ExecutorID, q.Slots, false)
	var job storeprotocol.Job
	for id := range j.active[q.Session.ExecutorID] {
		candidate := j.state.Jobs[id]
		if candidate.Spec.ExecutorID != q.Session.ExecutorID || candidate.State != storeprotocol.Pending || candidate.CancelRequested ||
			job.Spec.ID != "" && id >= job.Spec.ID {
			continue
		}
		if q.Slots > 0 && capacity.full(candidate.Spec.FileOperation) {
			continue
		}
		if j.signatureExpired(id, j.now()) {
			continue
		}
		auth := candidate.Spec.Authorization
		grant := j.agentGrants(auth.User, auth.WorkspaceID, auth.AgentID)[executorOperation{auth.ExecutorID, auth.Operation}]
		if !grant.allows() || len(j.state.Envelopes[id]) == 0 {
			continue
		}
		ws, err := j.readWorkspace(auth.WorkspaceID)
		a := ws.Agents[auth.AgentID]
		if err != nil || a.Lifecycle != storeprotocol.ActiveAgent || a.HeldJobs[id] || ws.Owner != auth.User || candidate.Spec.WorkerID != "" && !j.workerOwnsWorkspace(ws, candidate.Spec.WorkerID) {
			continue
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
	job.ClaimedAt = now
	if !job.QueuedAt.IsZero() {
		job.Trace.Queue = max(0, now.Sub(job.QueuedAt))
	}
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
