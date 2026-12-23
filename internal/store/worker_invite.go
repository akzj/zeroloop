package store

import (
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"crypto/x509"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// WorkerInvitationSpec is admin-created; TokenHash is a digest only.
type WorkerInvitation struct {
	Spec          storeprotocol.WorkerInvitationSpec `json:"spec"`
	ActorID       string                             `json:"actor_id"`
	PublicKeyHash [32]byte                           `json:"public_key_hash"`
	Certificate   []byte                             `json:"certificate,omitempty"`
	SignPublicKey []byte                             `json:"sign_public_key,omitempty"`
}

func validWorkerInvite(s storeprotocol.WorkerInvitationSpec) bool {
	return validID.MatchString(s.ID) && validID.MatchString(s.WorkerID) && s.TokenHash != ([32]byte{}) && !s.ExpiresAt.IsZero()
}

func (s snapshot) validWorkerInvites() bool {
	for id, inv := range s.WorkerInvites {
		if id != inv.Spec.ID || !validWorkerInvite(inv.Spec) || !validID.MatchString(inv.ActorID) {
			return false
		}
		if len(inv.SignPublicKey) != 0 && len(inv.SignPublicKey) != ed25519.PublicKeySize {
			return false
		}
	}
	return true
}

func (j *JSON) CreateWorkerInvite(ctx context.Context, actor string, spec storeprotocol.WorkerInvitationSpec) error {
	if !validID.MatchString(actor) || !validWorkerInvite(spec) {
		return storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	now := j.now()
	if !now.Before(spec.ExpiresAt) || spec.ExpiresAt.After(now.Add(maxInviteAge)) {
		return storeprotocol.ErrInvalid
	}
	if _, ok := j.state.WorkerInvites[spec.ID]; ok {
		return storeprotocol.ErrConflict
	}
	if _, ok := j.state.Workers[spec.WorkerID]; ok {
		return storeprotocol.ErrConflict
	}
	if _, ok := j.state.Executors[spec.WorkerID]; ok {
		return storeprotocol.ErrConflict
	}
	next := j.state
	next.WorkerInvites = cloneMap(next.WorkerInvites)
	next.WorkerInvites[spec.ID] = WorkerInvitation{Spec: spec, ActorID: actor}
	return j.publish(next)
}

// RedeemWorkerInvite binds the first mTLS key and task-signing public key, then
// registers the Worker. Retries with the same keys return the existing Worker.
func (j *JSON) RedeemWorkerInvite(ctx context.Context, id string, tokenHash, keyHash [32]byte, signPub ed25519.PublicKey) (storeprotocol.Worker, error) {
	if !validID.MatchString(id) || tokenHash == ([32]byte{}) || keyHash == ([32]byte{}) || len(signPub) != ed25519.PublicKeySize {
		return storeprotocol.Worker{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Worker{}, err
	}
	invite, ok := j.state.WorkerInvites[id]
	now := j.now()
	if !ok || subtle.ConstantTimeCompare(invite.Spec.TokenHash[:], tokenHash[:]) != 1 || !now.Before(invite.Spec.ExpiresAt) {
		return storeprotocol.Worker{}, storeprotocol.ErrFenced
	}
	spec := invite.Spec
	if invite.PublicKeyHash != ([32]byte{}) {
		w := j.state.Workers[spec.WorkerID]
		if invite.PublicKeyHash != keyHash || !subtleEqualBytes(invite.SignPublicKey, signPub) || w.State != storeprotocol.WorkerActive {
			return storeprotocol.Worker{}, storeprotocol.ErrFenced
		}
		return w, nil
	}
	if _, ok := j.state.Workers[spec.WorkerID]; ok {
		return storeprotocol.Worker{}, storeprotocol.ErrConflict
	}
	if _, ok := j.state.Executors[spec.WorkerID]; ok {
		return storeprotocol.Worker{}, storeprotocol.ErrConflict
	}
	w := storeprotocol.Worker{ID: spec.WorkerID, State: storeprotocol.WorkerActive}
	next := j.state
	next.Workers = cloneWorkers(next.Workers)
	next.WorkerKeys = cloneWorkerKeys(next.WorkerKeys)
	next.WorkerSignKeys = cloneByteMap(next.WorkerSignKeys)
	next.WorkerInvites = cloneMap(next.WorkerInvites)
	next.Workers[spec.WorkerID] = w
	next.WorkerKeys[spec.WorkerID] = keyHash
	next.WorkerSignKeys[spec.WorkerID] = append([]byte(nil), signPub...)
	invite.PublicKeyHash = keyHash
	invite.SignPublicKey = append([]byte(nil), signPub...)
	next.WorkerInvites[id] = invite
	if err := j.publish(next); err != nil {
		return storeprotocol.Worker{}, err
	}
	return w, nil
}

func (j *JSON) PublishWorkerCertificate(ctx context.Context, id string, tokenHash, keyHash [32]byte, cert []byte) ([]byte, error) {
	if !validID.MatchString(id) || tokenHash == ([32]byte{}) || keyHash == ([32]byte{}) {
		return nil, storeprotocol.ErrInvalid
	}
	if len(cert) > 8192 {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	invite, ok := j.state.WorkerInvites[id]
	if !ok || subtle.ConstantTimeCompare(invite.Spec.TokenHash[:], tokenHash[:]) != 1 || invite.PublicKeyHash != keyHash {
		return nil, storeprotocol.ErrFenced
	}
	if len(invite.Certificate) != 0 {
		if len(cert) != 0 {
			return nil, storeprotocol.ErrConflict
		}
		return append([]byte(nil), invite.Certificate...), nil
	}
	if len(cert) == 0 {
		return nil, storeprotocol.ErrNotFound
	}
	if _, err := x509.ParseCertificate(cert); err != nil {
		return nil, storeprotocol.ErrInvalid
	}
	next := j.state
	next.WorkerInvites = cloneMap(next.WorkerInvites)
	invite.Certificate = append([]byte(nil), cert...)
	next.WorkerInvites[id] = invite
	if err := j.publish(next); err != nil {
		return nil, err
	}
	return append([]byte(nil), cert...), nil
}
