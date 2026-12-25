package centerenroll

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

// WorkerEnrollment extends Executor Enrollment with Worker invite/redeem.
type WorkerEnrollment interface {
	enrollmentprotocol.Registry
	CreateWorkerInvite(context.Context, string, enrollmentprotocol.WorkerInvitationSpec) error
	RedeemWorkerInvite(context.Context, string, [32]byte, [32]byte, ed25519.PublicKey) (enrollmentprotocol.Worker, error)
	PublishWorkerCertificate(context.Context, string, [32]byte, [32]byte, []byte) ([]byte, error)
}

func (s Service) workerStore() (WorkerEnrollment, error) {
	ws, ok := s.Store.(WorkerEnrollment)
	if !ok {
		return nil, enrollmentprotocol.ErrUnavailable
	}
	return ws, nil
}

// InviteWorker issues one-time credentials for Worker enrollment.
func (s Service) InviteWorker(ctx context.Context, actor, workerID string, expiresAt time.Time) (Credentials, error) {
	ws, err := s.workerStore()
	if err != nil {
		return Credentials{}, err
	}
	var secret [tokenSize]byte
	var id [16]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Credentials{}, err
	}
	if _, err := rand.Read(id[:]); err != nil {
		return Credentials{}, err
	}
	spec := enrollmentprotocol.WorkerInvitationSpec{
		ID: hex.EncodeToString(id[:]), WorkerID: workerID,
		TokenHash: sha256.Sum256(secret[:]), ExpiresAt: expiresAt,
	}
	if err := ws.CreateWorkerInvite(ctx, actor, spec); err != nil {
		return Credentials{}, err
	}
	return Credentials{ID: spec.ID, Token: base64.RawURLEncoding.EncodeToString(secret[:])}, nil
}

type workerSigner interface {
	IssueWorker(context.Context, string, ed25519.PublicKey) ([]byte, error)
}

// IssueWorker redeems a Worker invite with CSR + task signing public key.
func (i Issuer) IssueWorker(ctx context.Context, creds Credentials, csrDER []byte, signPub ed25519.PublicKey) ([]byte, error) {
	ws, err := i.Enrollment.workerStore()
	if err != nil || i.Signer == nil || i.Roots == nil {
		return nil, enrollmentprotocol.ErrUnavailable
	}
	if len(creds.Token) != base64.RawURLEncoding.EncodedLen(tokenSize) || len(csrDER) == 0 || len(csrDER) > 4096 || len(signPub) != ed25519.PublicKeySize {
		return nil, enrollmentprotocol.ErrInvalid
	}
	secret, err := base64.RawURLEncoding.Strict().DecodeString(creds.Token)
	if err != nil || len(secret) != tokenSize {
		return nil, enrollmentprotocol.ErrInvalid
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil || csr.CheckSignature() != nil {
		return nil, enrollmentprotocol.ErrInvalid
	}
	pub, ok := csr.PublicKey.(ed25519.PublicKey)
	if !ok {
		return nil, enrollmentprotocol.ErrInvalid
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, enrollmentprotocol.ErrInvalid
	}
	token, key := sha256.Sum256(secret), sha256.Sum256(spki)
	node, err := ws.RedeemWorkerInvite(ctx, creds.ID, token, key, signPub)
	if err != nil {
		return nil, err
	}
	stored, err := ws.PublishWorkerCertificate(ctx, creds.ID, token, key, nil)
	if err == nil {
		if err := i.verifyWorker(ctx, node, stored); err != nil {
			return nil, err
		}
		return i.admit(ctx, creds.ID, stored)
	}
	if !errors.Is(err, enrollmentprotocol.ErrNotFound) {
		return nil, err
	}
	wi, ok := i.Signer.(workerSigner)
	if !ok {
		return nil, enrollmentprotocol.ErrUnavailable
	}
	candidate, err := wi.IssueWorker(ctx, node.ID, pub)
	if err != nil {
		return nil, enrollmentprotocol.ErrUnavailable
	}
	if err := i.verifyWorker(ctx, node, candidate); err != nil {
		return nil, err
	}
	stored, err = ws.PublishWorkerCertificate(ctx, creds.ID, token, key, candidate)
	if err != nil {
		return nil, err
	}
	if err := i.verifyWorker(ctx, node, stored); err != nil {
		return nil, err
	}
	return i.admit(ctx, creds.ID, stored)
}

func (i Issuer) verifyWorker(ctx context.Context, node enrollmentprotocol.Worker, der []byte) error {
	if len(der) == 0 || len(der) > 8192 {
		return enrollmentprotocol.ErrInvalid
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return enrollmentprotocol.ErrInvalid
	}
	chains, err := c.Verify(x509.VerifyOptions{Roots: i.Roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	if err != nil {
		return centeridentity.ErrDenied
	}
	a, err := centeridentity.New(i.Enrollment.Store, centeridentity.Worker, i.TrustDomain)
	if err != nil {
		return err
	}
	p, err := a.Verify(ctx, tls.ConnectionState{PeerCertificates: []*x509.Certificate{c}, VerifiedChains: chains})
	if err != nil {
		return err
	}
	if p.Node().ID != node.ID {
		return centeridentity.ErrDenied
	}
	return nil
}
