package store

import (
	"context"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

var _ storeprotocol.SealedObjects = (*JSON)(nil)

func (s snapshot) validSealed() bool {
	for id, env := range s.Sealed {
		if !validID.MatchString(id) || !validSealedEnvelope(env) {
			return false
		}
	}
	return true
}

func validSealedEnvelope(env centersecret.Envelope) bool {
	return env.Valid()
}

func cloneSealed(env centersecret.Envelope) centersecret.Envelope {
	return env.Clone()
}

func (j *JSON) PutSealed(ctx context.Context, id string, env centersecret.Envelope) error {
	if !validID.MatchString(id) || !validSealedEnvelope(env) {
		return storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	if existing, ok := j.state.Sealed[id]; ok {
		if existing.Equal(env) {
			return nil
		}
		return storeprotocol.ErrConflict
	}
	next := j.state
	next.Sealed = cloneMap(next.Sealed)
	next.Sealed[id] = cloneSealed(env)
	return j.publish(next)
}

func (j *JSON) GetSealed(ctx context.Context, id string) (centersecret.Envelope, error) {
	if !validID.MatchString(id) {
		return centersecret.Envelope{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centersecret.Envelope{}, err
	}
	env, ok := j.state.Sealed[id]
	if !ok {
		return centersecret.Envelope{}, storeprotocol.ErrNotFound
	}
	return cloneSealed(env), nil
}
