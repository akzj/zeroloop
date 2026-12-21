package centerstore

import (
	"context"
	"encoding/json"
)

const maxEnvelopeBytes = 64 << 10

// Envelopes persists Worker-signed opaque job envelopes until Executor launch.
type Envelopes interface {
	PutEnvelope(ctx context.Context, jobID string, raw []byte) error
	GetEnvelope(ctx context.Context, jobID string) ([]byte, error)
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
