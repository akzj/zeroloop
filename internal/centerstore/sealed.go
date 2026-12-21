package centerstore

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/akzj/zeroloop/internal/centersecret"
)

// Cap sealed object ciphertext so the JSON development snapshot stays bounded.
const maxSealedCiphertext = 1 << 20

// SealedObjects persists centersecret envelopes. Center stores ciphertext only
// and never holds the seal master.
type SealedObjects interface {
	PutSealed(ctx context.Context, id string, env centersecret.Envelope) error
	GetSealed(ctx context.Context, id string) (centersecret.Envelope, error)
}

var _ SealedObjects = (*JSON)(nil)

func (s snapshot) validSealed() bool {
	for id, env := range s.Sealed {
		if !validID.MatchString(id) || !validSealedEnvelope(env) {
			return false
		}
	}
	return true
}

func validSealedEnvelope(env centersecret.Envelope) bool {
	return len(env.Nonce) > 0 && len(env.Ciphertext) > 0 && len(env.Ciphertext) <= maxSealedCiphertext && len(env.WrappedKey) > 0
}

func cloneSealed(env centersecret.Envelope) centersecret.Envelope {
	return centersecret.Envelope{
		Nonce:      append([]byte(nil), env.Nonce...),
		Ciphertext: append([]byte(nil), env.Ciphertext...),
		WrappedKey: append([]byte(nil), env.WrappedKey...),
	}
}

func (j *JSON) PutSealed(ctx context.Context, id string, env centersecret.Envelope) error {
	if !validID.MatchString(id) || !validSealedEnvelope(env) {
		return ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	if existing, ok := j.state.Sealed[id]; ok {
		if sealedEqual(existing, env) {
			return nil
		}
		return ErrConflict
	}
	next := j.state
	next.Sealed = cloneMap(next.Sealed)
	next.Sealed[id] = cloneSealed(env)
	return j.publish(next)
}

func (j *JSON) GetSealed(ctx context.Context, id string) (centersecret.Envelope, error) {
	if !validID.MatchString(id) {
		return centersecret.Envelope{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centersecret.Envelope{}, err
	}
	env, ok := j.state.Sealed[id]
	if !ok {
		return centersecret.Envelope{}, ErrNotFound
	}
	return cloneSealed(env), nil
}

func sealedEqual(a, b centersecret.Envelope) bool {
	return bytes.Equal(a.Nonce, b.Nonce) && bytes.Equal(a.Ciphertext, b.Ciphertext) && bytes.Equal(a.WrappedKey, b.WrappedKey)
}

// Marshal helpers keep HTTP adapters from depending on encoding details.
func EncodeSealed(env centersecret.Envelope) ([]byte, error) {
	if !validSealedEnvelope(env) {
		return nil, ErrInvalid
	}
	return json.Marshal(cloneSealed(env))
}

func DecodeSealed(raw []byte) (centersecret.Envelope, error) {
	var env centersecret.Envelope
	if json.Unmarshal(raw, &env) != nil || !validSealedEnvelope(env) {
		return centersecret.Envelope{}, ErrInvalid
	}
	return cloneSealed(env), nil
}
