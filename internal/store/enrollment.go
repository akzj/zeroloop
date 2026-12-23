package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"time"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

const maxInviteAge = 15 * time.Minute

type Invitation struct {
	Spec          storeprotocol.InvitationSpec `json:"spec"`
	ActorID       string                       `json:"actor_id"`
	PublicKeyHash [32]byte                     `json:"public_key_hash"`
	Certificate   []byte                       `json:"certificate,omitempty"`
}

var _ storeprotocol.Enrollment = (*JSON)(nil)

func (j *JSON) CreateExecutorInvite(ctx context.Context, actor string, spec storeprotocol.InvitationSpec) error {
	if !validID.MatchString(actor) || !validExecutorInvite(spec) {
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
	if _, ok := j.state.Invitations[spec.ID]; ok {
		return storeprotocol.ErrConflict
	}
	if _, ok := j.state.Executors[spec.ExecutorID]; ok {
		return storeprotocol.ErrConflict
	}
	if _, ok := j.byName(spec.Name); ok || j.reserved(spec.ExecutorID, spec.Name, now) {
		return storeprotocol.ErrConflict
	}
	next := j.state
	next.Invitations = cloneMap(next.Invitations)
	next.Invitations[spec.ID] = Invitation{Spec: spec, ActorID: actor}
	return j.publish(next)
}

func (j *JSON) RedeemExecutorInvite(ctx context.Context, id string, tokenHash, keyHash [32]byte) (storeprotocol.Executor, error) {
	if !validID.MatchString(id) || tokenHash == ([32]byte{}) || keyHash == ([32]byte{}) {
		return storeprotocol.Executor{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Executor{}, err
	}
	invite, ok := j.state.Invitations[id]
	now := j.now()
	if !ok || subtle.ConstantTimeCompare(invite.Spec.TokenHash[:], tokenHash[:]) != 1 || !now.Before(invite.Spec.ExpiresAt) {
		return storeprotocol.Executor{}, storeprotocol.ErrFenced
	}
	spec := invite.Spec
	if invite.PublicKeyHash != ([32]byte{}) {
		node := j.state.Executors[spec.ExecutorID]
		if invite.PublicKeyHash != keyHash || node.State != storeprotocol.Active {
			return storeprotocol.Executor{}, storeprotocol.ErrFenced
		}
		return node, nil
	}
	if _, ok := j.byName(spec.Name); ok {
		return storeprotocol.Executor{}, storeprotocol.ErrConflict
	}
	node := storeprotocol.Executor{ID: spec.ExecutorID, Name: spec.Name, State: storeprotocol.Active}
	next := recordNode(j.state, node, invite.ActorID, storeprotocol.Registered, now)
	next.Invitations = cloneMap(next.Invitations)
	next.NodeKeys = cloneMap(next.NodeKeys)
	invite.PublicKeyHash = keyHash
	next.Invitations[id] = invite
	next.NodeKeys[node.ID] = keyHash
	if err := j.publish(next); err != nil {
		return storeprotocol.Executor{}, err
	}
	return node, nil
}

// PublishExecutorCertificate persists one response before it may be served.
// Only a trusted issuer adapter should call this, after checking the chain,
// role, identity and validity. This layer additionally binds the certificate
// key to the redeemed invitation and rejects disabled nodes.
func (j *JSON) PublishExecutorCertificate(ctx context.Context, id string, token, key [32]byte, candidate []byte) ([]byte, error) {
	if !validID.MatchString(id) || token == ([32]byte{}) || key == ([32]byte{}) || len(candidate) > 8192 {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	invite, ok := j.state.Invitations[id]
	node := j.state.Executors[invite.Spec.ExecutorID]
	if !ok || node.State != storeprotocol.Active || !j.now().Before(invite.Spec.ExpiresAt) ||
		invitedHashMismatch(invite, token, key) {
		return nil, storeprotocol.ErrFenced
	}
	if len(invite.Certificate) != 0 {
		return bytes.Clone(invite.Certificate), nil
	}
	if len(candidate) == 0 {
		return nil, storeprotocol.ErrNotFound
	}
	if !certificateMatches(candidate, key) {
		return nil, storeprotocol.ErrInvalid
	}
	next := j.state
	next.Invitations = cloneMap(next.Invitations)
	invite.Certificate = bytes.Clone(candidate)
	next.Invitations[id] = invite
	if err := j.publish(next); err != nil {
		return nil, err
	}
	return bytes.Clone(invite.Certificate), nil
}

func invitedHashMismatch(i Invitation, token, key [32]byte) bool {
	return subtle.ConstantTimeCompare(i.Spec.TokenHash[:], token[:]) != 1 || i.PublicKeyHash != key
}

func certificateMatches(der []byte, key [32]byte) bool {
	c, err := x509.ParseCertificate(der)
	return err == nil && !c.IsCA && sha256.Sum256(c.RawSubjectPublicKeyInfo) == key
}

// IDs reserved by expired invitations are never reused; human names may be
// reused after expiry or, for a redeemed invitation, node deregistration.
func (j *JSON) reserved(id, name string, now time.Time) bool {
	for _, i := range j.state.Invitations {
		if i.Spec.ExecutorID == id || (i.Spec.Name == name && i.PublicKeyHash == ([32]byte{}) && now.Before(i.Spec.ExpiresAt)) {
			return true
		}
	}
	return false
}

func validExecutorInvite(i storeprotocol.InvitationSpec) bool {
	return validID.MatchString(i.ID) && validID.MatchString(i.ExecutorID) && validName.MatchString(i.Name) && i.TokenHash != ([32]byte{}) && !i.ExpiresAt.IsZero()
}

func (s snapshot) validEnrollment() bool {
	reservedIDs := make(map[string]bool, len(s.Invitations))
	bound := 0
	for id, i := range s.Invitations {
		if id != i.Spec.ID || !validExecutorInvite(i.Spec) || !validID.MatchString(i.ActorID) || reservedIDs[i.Spec.ExecutorID] {
			return false
		}
		reservedIDs[i.Spec.ExecutorID] = true
		node, ok := s.Executors[i.Spec.ExecutorID]
		if i.PublicKeyHash == ([32]byte{}) {
			if ok || len(i.Certificate) != 0 {
				return false
			}
			continue
		}
		if !ok || node.Name != i.Spec.Name || s.NodeKeys[node.ID] != i.PublicKeyHash {
			return false
		}
		if len(i.Certificate) != 0 && (len(i.Certificate) > 8192 || !certificateMatches(i.Certificate, i.PublicKeyHash)) {
			return false
		}
		bound++
	}
	return bound == len(s.NodeKeys)
}
