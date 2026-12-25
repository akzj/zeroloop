package centerenroll

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/jsonfile"
)

type Renewal struct {
	executor, worker *centeridentity.Authenticator
	signer           Signer
	roots            *x509.CertPool
	path             string
	mu               sync.Mutex
}

type renewalRecord struct {
	OldNotAfter time.Time
	Certificate []byte
}

func NewRenewal(path string, registry centeridentity.Registry, signer Signer, roots *x509.CertPool, domain string) (*Renewal, error) {
	if signer == nil || roots == nil {
		return nil, enrollmentprotocol.ErrUnavailable
	}
	identity, err := centeridentity.New(registry, centeridentity.Executor, domain)
	if err != nil {
		return nil, err
	}
	worker, err := centeridentity.New(registry, centeridentity.Worker, domain)
	if err != nil {
		return nil, err
	}
	return &Renewal{executor: identity, worker: worker, signer: signer, roots: roots, path: path}, nil
}

func (r *Renewal) issue(ctx context.Context, identity *centeridentity.Authenticator, state tls.ConnectionState, csrDER []byte) ([]byte, error) {
	principal, err := identity.Verify(ctx, state)
	if err != nil {
		return nil, err
	}
	old := state.PeerCertificates[0]
	if len(csrDER) == 0 || len(csrDER) > 4096 {
		return nil, enrollmentprotocol.ErrInvalid
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil || csr.CheckSignature() != nil || sha256.Sum256(csr.RawSubjectPublicKeyInfo) != centeridentity.PublicKeyHash(old) {
		return nil, centeridentity.ErrDenied
	}
	key, ok := csr.PublicKey.(ed25519.PublicKey)
	if !ok || time.Until(old.NotAfter) > old.NotAfter.Sub(old.NotBefore)/2 {
		return nil, centeridentity.ErrDenied
	}
	certificate, err := r.issueOnce(ctx, principal.Node(), old, key)
	if err != nil {
		return nil, err
	}
	if err := identity.Recheck(ctx, principal); err != nil {
		return nil, err
	}
	return certificate, nil
}

func (r *Renewal) issueOnce(ctx context.Context, node centeridentity.Node, old *x509.Certificate, key ed25519.PublicKey) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	records := make(map[string]renewalRecord)
	if err := jsonfile.Read(r.path, &records); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	id := fmt.Sprintf("%s:%x", node.ID, sha256.Sum256(old.Raw))
	if entry, ok := records[id]; ok {
		if err := r.verifyCertificate(old, entry.Certificate); err != nil {
			return nil, err
		}
		// A previous attempt may have renamed the table before its directory sync failed.
		return entry.Certificate, jsonfile.SyncDir(filepath.Dir(r.path))
	}
	var cert []byte
	var err error
	switch node.Role {
	case centeridentity.Executor:
		cert, err = r.signer.IssueExecutor(ctx, enrollmentprotocol.Executor{ID: node.ID}, key)
	case centeridentity.Worker:
		signer, ok := r.signer.(workerSigner)
		if !ok {
			return nil, enrollmentprotocol.ErrUnavailable
		}
		cert, err = signer.IssueWorker(ctx, node.ID, key)
	default:
		return nil, centeridentity.ErrDenied
	}
	if err != nil {
		return nil, err
	}
	if err := r.verifyCertificate(old, cert); err != nil {
		return nil, err
	}
	for id, record := range records {
		if !time.Now().Before(record.OldNotAfter) {
			delete(records, id)
		}
	}
	if records == nil {
		records = make(map[string]renewalRecord)
	}
	records[id] = renewalRecord{OldNotAfter: old.NotAfter, Certificate: cert}
	if err := jsonfile.Write(r.path, records); err != nil {
		return nil, err
	}
	return cert, nil
}

func (r *Renewal) verifyCertificate(old *x509.Certificate, der []byte) error {
	if len(der) > 8192 {
		return enrollmentprotocol.ErrUnavailable
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil || cert.IsCA || len(cert.URIs) != 1 || cert.URIs[0].String() != old.URIs[0].String() ||
		centeridentity.PublicKeyHash(cert) != centeridentity.PublicKeyHash(old) || !cert.NotAfter.After(old.NotAfter) {
		return enrollmentprotocol.ErrUnavailable
	}
	_, err = cert.Verify(x509.VerifyOptions{Roots: r.roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	return err
}
