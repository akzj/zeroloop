package store

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

const maxEnvelopeBytes = 64 << 10

func (j *JSON) SubmitSealedJob(ctx context.Context, q storeprotocol.SealedJobSubmission) (storeprotocol.Job, error) {
	if !validJobSpec(q.Spec) || !q.Spec.Authorization.Valid() || !json.Valid(q.Envelope) ||
		len(q.Envelope) > maxEnvelopeBytes || !validSealedEnvelope(q.Content) {
		return storeprotocol.Job{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Job{}, err
	}
	if q.Spec.WorkerID == "" && len(j.state.AuthorityKeys) != 0 {
		return storeprotocol.Job{}, storeprotocol.ErrInvalid
	}
	auth := q.Spec.Authorization
	ws, err := j.readWorkspace(auth.WorkspaceID)
	if err != nil {
		if q.Spec.WorkerID == "" {
			return storeprotocol.Job{}, storeprotocol.ErrUnavailable
		}
		return storeprotocol.Job{}, err
	}
	if ws.Owner != auth.User || q.Spec.WorkerID != "" && !j.workerOwnsWorkspace(ws, q.Spec.WorkerID) {
		return storeprotocol.Job{}, storeprotocol.ErrFenced
	}
	if _, exists := j.state.Jobs[q.Spec.ID]; !exists && ws.Agents[auth.AgentID].Lifecycle != storeprotocol.ActiveAgent {
		return storeprotocol.Job{}, storeprotocol.ErrFenced
	}
	maxJobs := ws.Budget.MaxJobs
	if j.state.Executors[q.Spec.ExecutorID].State != storeprotocol.Active {
		return storeprotocol.Job{}, storeprotocol.ErrFenced
	}
	grant := j.agentGrants(auth.User, auth.WorkspaceID, auth.AgentID)[executorOperation{auth.ExecutorID, auth.Operation}]
	if !grant.allows() {
		return storeprotocol.Job{}, storeprotocol.ErrFenced
	}
	if existing, ok := j.state.Jobs[q.Spec.ID]; ok {
		if existing.Spec != q.Spec || !bytes.Equal(j.state.Envelopes[q.Spec.ID], q.Envelope) ||
			!j.state.Sealed[q.Spec.ContentRef].Equal(q.Content) {
			return storeprotocol.Job{}, storeprotocol.ErrConflict
		}
		return existing, nil
	}
	if _, exists := j.state.Sealed[q.Spec.ContentRef]; exists {
		return storeprotocol.Job{}, storeprotocol.ErrConflict
	}
	if _, exists := j.state.Envelopes[q.Spec.ID]; exists {
		return storeprotocol.Job{}, storeprotocol.ErrConflict
	}
	if !q.Spec.FileOperation && maxJobs > 0 && j.activeJobs(auth.WorkspaceID) >= maxJobs {
		return storeprotocol.Job{}, storeprotocol.ErrJobBudget
	}
	// Reject before persisting the short-lived signature. Reconciliation of
	// an existing ID above must still succeed at capacity.
	if q.Immediate {
		session := j.state.Sessions[q.Spec.ExecutorID]
		if session.Epoch == 0 || session.Closed {
			return storeprotocol.Job{}, storeprotocol.ErrExecutorOffline
		}
		if j.availableSlots(q.Spec.ExecutorID, max(1, j.dispatchSlots[q.Spec.ExecutorID]), true).full(q.Spec.FileOperation) {
			return storeprotocol.Job{}, storeprotocol.ErrExecutorBusy
		}
	}
	job := storeprotocol.Job{QueuedAt: j.now().UTC(), ExecutorEnvironment: j.state.ExecutorProfiles[q.Spec.ExecutorID].Environment, Spec: q.Spec, State: storeprotocol.Pending}
	next := j.state
	next.Jobs = cloneMap(next.Jobs)
	next.Envelopes = cloneMap(next.Envelopes)
	next.Sealed = cloneMap(next.Sealed)
	next.Jobs[job.Spec.ID] = job
	next.Envelopes[q.Spec.ID] = append(json.RawMessage(nil), q.Envelope...)
	next.Sealed[q.Spec.ContentRef] = cloneSealed(q.Content)
	if err := j.publish(next, jobChange(job, event.JobAvailable), jobChange(job, event.JobStateChanged)); err != nil {
		return storeprotocol.Job{}, err
	}
	return job, nil
}

var _ storeprotocol.SealedJobSubmitter = (*JSON)(nil)

func (s snapshot) validEnvelopes() bool {
	for id := range s.Envelopes {
		if !validID.MatchString(id) {
			return false
		}
	}
	return true
}
