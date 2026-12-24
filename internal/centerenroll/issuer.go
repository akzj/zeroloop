package centerenroll

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

// Signer is a trusted external issuance adapter, never a Center forwarding
// interface. It may produce competing candidates, but only the durable winner
// is returned to the node. Candidates must not be published by the signer.
type Signer interface {
	IssueExecutor(context.Context, enrollmentprotocol.Executor, ed25519.PublicKey) ([]byte, error)
}

type Issuer struct {
	Enrollment  Service
	Signer      Signer
	Roots       *x509.CertPool
	TrustDomain string
	Renewal     *Renewal
	// Admit commits the verified certificate binding before the certificate is returned.
	Admit func(context.Context, string) error
}

// Issue runs proof of possession, verifies the issuer's output against the
// independent client trust roots and node binding, then durably commits the
// response. Even a retry must reprove the same key and pass current checks.
func (i Issuer) Issue(ctx context.Context, creds Credentials, csr []byte) ([]byte, error) {
	if i.Signer == nil || i.Roots == nil || i.Enrollment.Store == nil {
		return nil, enrollmentprotocol.ErrUnavailable
	}
	node, pub, err := i.Enrollment.Bind(ctx, creds, csr)
	if err != nil {
		return nil, err
	}
	secret, _ := base64.RawURLEncoding.Strict().DecodeString(creds.Token) // Bind already validated the input.
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, enrollmentprotocol.ErrInvalid
	}
	token, key := sha256.Sum256(secret), sha256.Sum256(spki)
	stored, err := i.Enrollment.Store.PublishExecutorCertificate(ctx, creds.ID, token, key, nil)
	if err == nil {
		if err := i.verify(ctx, node, stored); err != nil {
			return nil, err
		}
		return i.admit(ctx, creds.ID, stored)
	}
	if !errors.Is(err, enrollmentprotocol.ErrNotFound) {
		return nil, err
	}
	candidate, err := i.Signer.IssueExecutor(ctx, node, pub)
	if err != nil {
		return nil, enrollmentprotocol.ErrUnavailable
	}
	if err := i.verify(ctx, node, candidate); err != nil {
		return nil, err
	}
	stored, err = i.Enrollment.Store.PublishExecutorCertificate(ctx, creds.ID, token, key, candidate)
	if err != nil {
		return nil, err
	}
	if err := i.verify(ctx, node, stored); err != nil {
		return nil, err
	}
	return i.admit(ctx, creds.ID, stored)
}

func (i Issuer) verify(ctx context.Context, node enrollmentprotocol.Executor, der []byte) error {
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
	a, err := centeridentity.New(i.Enrollment.Store, centeridentity.Executor, i.TrustDomain)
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

func (i Issuer) admit(ctx context.Context, invitationID string, cert []byte) ([]byte, error) {
	if i.Admit != nil {
		if err := i.Admit(ctx, invitationID); err != nil {
			return nil, err
		}
	}
	return cert, nil
}
