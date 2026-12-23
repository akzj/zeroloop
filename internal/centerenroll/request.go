// Package centerenroll handles invitation credentials and proof of possession.
// It has no network listener and cannot issue certificates.
package centerenroll

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

const tokenSize = 32

type Service struct{ Store enrollmentprotocol.Registry }

// Credentials are disclosed once and must not be logged. The caller must
// authenticate and authorize the operator before creating an invitation.
type Credentials struct {
	ID    string
	Token string
}

func (s Service) Create(ctx context.Context, actor string, spec enrollmentprotocol.InvitationSpec) (Credentials, error) {
	var secret [tokenSize]byte
	var id [16]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Credentials{}, err
	}
	if _, err := rand.Read(id[:]); err != nil {
		return Credentials{}, err
	}
	spec.ID = hex.EncodeToString(id[:])
	spec.TokenHash = sha256.Sum256(secret[:])
	if err := s.Store.CreateExecutorInvite(ctx, actor, spec); err != nil {
		return Credentials{}, err
	}
	return Credentials{ID: spec.ID, Token: base64.RawURLEncoding.EncodeToString(secret[:])}, nil
}

// Bind verifies a PKCS#10 CSR signed by its own Ed25519 public key. Only that
// public key reaches the signer; the subject, SANs and other CSR fields do not
// select the registered identity or its permissions. Bind does not issue a cert.
func (s Service) Bind(ctx context.Context, creds Credentials, csrDER []byte) (enrollmentprotocol.Executor, ed25519.PublicKey, error) {
	if len(creds.Token) != base64.RawURLEncoding.EncodedLen(tokenSize) || len(csrDER) == 0 || len(csrDER) > 4096 {
		return enrollmentprotocol.Executor{}, nil, enrollmentprotocol.ErrInvalid
	}
	secret, err := base64.RawURLEncoding.Strict().DecodeString(creds.Token)
	if err != nil || len(secret) != tokenSize {
		return enrollmentprotocol.Executor{}, nil, enrollmentprotocol.ErrInvalid
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil || csr.CheckSignature() != nil {
		return enrollmentprotocol.Executor{}, nil, enrollmentprotocol.ErrInvalid
	}
	pub, ok := csr.PublicKey.(ed25519.PublicKey)
	if !ok {
		return enrollmentprotocol.Executor{}, nil, enrollmentprotocol.ErrInvalid
	}
	node, err := s.Store.RedeemExecutorInvite(ctx, creds.ID, sha256.Sum256(secret), sha256.Sum256(csr.RawSubjectPublicKeyInfo))
	if err != nil {
		return enrollmentprotocol.Executor{}, nil, err
	}
	return node, pub, nil
}
