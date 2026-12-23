package centerstore

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/akzj/zeroloop/internal/centersecret"
)

const maxEnvelopeBytes = 64 << 10

// Envelopes persists Worker-signed opaque job envelopes until Executor launch.
type Envelopes interface {
	PutEnvelope(ctx context.Context, jobID string, raw []byte) error
	GetEnvelope(ctx context.Context, jobID string) ([]byte, error)
}

type SealedJobSubmission struct {
	Spec     JobSpec
	Envelope []byte
	Content  centersecret.Envelope
}

type SealedJobSubmitter interface {
	SubmitSealedJob(context.Context, SealedJobSubmission) (Job, error)
}

func (j *JSON) SubmitSealedJob(ctx context.Context, q SealedJobSubmission) (Job, error) {
	if !validJobSpec(q.Spec) || !q.Spec.Authorization.Valid() || !json.Valid(q.Envelope) ||
		len(q.Envelope) > maxEnvelopeBytes || !validSealedEnvelope(q.Content) {
		return Job{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Job{}, err
	}
	if q.Spec.WorkerID != "" {
		auth := q.Spec.Authorization
		ws, err := j.readWorkspace(auth.WorkspaceID)
		if err != nil {
			return Job{}, err
		}
		if ws.Owner != auth.User || !j.workerOwnsWorkspace(ws, q.Spec.WorkerID) {
			return Job{}, ErrFenced
		}
	} else if j.state.RouteRevision != nil {
		return Job{}, ErrInvalid
	}
	if j.state.Executors[q.Spec.ExecutorID].State != Active {
		return Job{}, ErrFenced
	}
	authorized := false
	for _, grant := range j.state.Policy.Grants {
		if grant.Request == q.Spec.Authorization {
			authorized = grant.UserAllows && grant.AgentAllows && grant.ExecutorAllows
			break
		}
	}
	if !authorized {
		return Job{}, ErrFenced
	}
	if existing, ok := j.state.Jobs[q.Spec.ID]; ok {
		if existing.Spec != q.Spec || !bytes.Equal(j.state.Envelopes[q.Spec.ID], q.Envelope) ||
			!j.state.Sealed[q.Spec.ContentRef].Equal(q.Content) {
			return Job{}, ErrConflict
		}
		return existing, nil
	}
	if _, exists := j.state.Sealed[q.Spec.ContentRef]; exists {
		return Job{}, ErrConflict
	}
	if _, exists := j.state.Envelopes[q.Spec.ID]; exists {
		return Job{}, ErrConflict
	}
	job := Job{Spec: q.Spec, State: Pending}
	next := j.state
	next.Jobs = cloneMap(next.Jobs)
	next.Envelopes = cloneMap(next.Envelopes)
	next.Sealed = cloneMap(next.Sealed)
	next.Jobs[q.Spec.ID] = job
	next.Envelopes[q.Spec.ID] = append(json.RawMessage(nil), q.Envelope...)
	next.Sealed[q.Spec.ContentRef] = cloneSealed(q.Content)
	if err := j.publish(next); err != nil {
		return Job{}, err
	}
	return job, nil
}

var _ Envelopes = (*JSON)(nil)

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
		return ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	if existing, ok := j.state.Envelopes[jobID]; ok {
		if !bytes.Equal(existing, raw) {
			return ErrConflict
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
		return nil, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	raw, ok := j.state.Envelopes[jobID]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]byte(nil), raw...), nil
}
