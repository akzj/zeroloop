package store

import (
	"context"
	"crypto/ed25519"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// BindWorkerSignKey records the Worker task-signing public key once. A different
// key for the same Worker is rejected; identical retries succeed.
func (j *JSON) BindWorkerSignKey(ctx context.Context, id string, signPub ed25519.PublicKey) error {
	if !validID.MatchString(id) || len(signPub) != ed25519.PublicKeySize {
		return storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	if j.state.AuthorityKeys[id] != ([32]byte{}) {
		return storeprotocol.ErrFenced
	}
	w, ok := j.state.Workers[id]
	if !ok || w.State != storeprotocol.WorkerActive {
		return storeprotocol.ErrNotFound
	}
	cur := j.state.WorkerSignKeys[id]
	if len(cur) != 0 {
		if subtleEqualBytes(cur, signPub) {
			return nil
		}
		return storeprotocol.ErrConflict
	}
	next := j.state
	next.WorkerSignKeys = cloneByteMap(next.WorkerSignKeys)
	next.WorkerSignKeys[id] = append([]byte(nil), signPub...)
	return j.publish(next)
}

// WorkerSignKey returns the registered ed25519 task-signing public key.
func (j *JSON) WorkerSignKey(ctx context.Context, id string) (ed25519.PublicKey, error) {
	if !validID.MatchString(id) {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	raw, ok := j.state.WorkerSignKeys[id]
	if !ok || len(raw) != ed25519.PublicKeySize {
		return nil, storeprotocol.ErrNotFound
	}
	return append(ed25519.PublicKey(nil), raw...), nil
}

func subtleEqualBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := range a {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

func cloneByteMap(in map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(in)+1)
	for k, v := range in {
		out[k] = append([]byte(nil), v...)
	}
	return out
}
