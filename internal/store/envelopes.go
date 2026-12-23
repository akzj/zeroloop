package store

import (
	"bytes"
	"context"
	"encoding/json"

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
	if q.Spec.WorkerID != "" {
		auth := q.Spec.Authorization
		ws, err := j.readWorkspace(auth.WorkspaceID)
		if err != nil {
			return storeprotocol.Job{}, err
		}
		if ws.Owner != auth.User || !j.workerOwnsWorkspace(ws, q.Spec.WorkerID) {
			return storeprotocol.Job{}, storeprotocol.ErrFenced
		}
	} else if j.state.RouteRevision != nil {
		return storeprotocol.Job{}, storeprotocol.ErrInvalid
	}
	if j.state.Executors[q.Spec.ExecutorID].State != storeprotocol.Active {
		return storeprotocol.Job{}, storeprotocol.ErrFenced
	}
	authorized := false
	for _, grant := range j.state.Policy.Grants {
		if grant.Request == q.Spec.Authorization {
			authorized = grant.UserAllows && grant.AgentAllows && grant.ExecutorAllows
			break
		}
	}
	if !authorized {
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
	job := storeprotocol.Job{Spec: q.Spec, State: storeprotocol.Pending}
	next := j.state
	next.Jobs = cloneMap(next.Jobs)
	next.Envelopes = cloneMap(next.Envelopes)
	next.Sealed = cloneMap(next.Sealed)
	next.Jobs[q.Spec.ID] = job
	next.Envelopes[q.Spec.ID] = append(json.RawMessage(nil), q.Envelope...)
	next.Sealed[q.Spec.ContentRef] = cloneSealed(q.Content)
	if err := j.publish(next); err != nil {
		return storeprotocol.Job{}, err
	}
	return job, nil
}

var _ storeprotocol.Envelopes = (*JSON)(nil)

func (s snapshot) validEnvelopes() bool {
	for id := range s.Envelopes {
		if !validID.MatchString(id) {
			return false
		}
	}
	return true
}

func (j *JSON) PutEnvelope(ctx context.Context, jobID string, raw []byte) error {
	if !validID.MatchString(jobID) || len(raw) == 0 || len(raw) > maxEnvelopeBytes {
		return storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	if existing, ok := j.state.Envelopes[jobID]; ok {
		if !bytes.Equal(existing, raw) {
			return storeprotocol.ErrConflict
		}
		return nil
	}
	next := j.state
	next.Envelopes = cloneMap(next.Envelopes)
	next.Envelopes[jobID] = append(json.RawMessage(nil), raw...)
	return j.publish(next)
}

func (j *JSON) GetEnvelope(ctx context.Context, jobID string) ([]byte, error) {
	if !validID.MatchString(jobID) {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	raw, ok := j.state.Envelopes[jobID]
	if !ok {
		return nil, storeprotocol.ErrNotFound
	}
	return append([]byte(nil), raw...), nil
}
