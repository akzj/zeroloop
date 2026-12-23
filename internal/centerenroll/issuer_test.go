package centerenroll

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"math/big"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

type signFunc func(context.Context, enrollmentprotocol.Executor, ed25519.PublicKey) ([]byte, error)

func (s signFunc) IssueExecutor(ctx context.Context, n enrollmentprotocol.Executor, p ed25519.PublicKey) ([]byte, error) {
	return s(ctx, n, p)
}

func TestConcurrentIssueRecoversOneCertificateAfterReopen(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "registry.json")
	store, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	service := Service{Store: store}
	now := time.Now()
	creds, err := service.Create(ctx, "operator", enrollmentprotocol.InvitationSpec{ExecutorID: "node-a", Name: "db", ExpiresAt: now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int64
	signer := signFunc(func(ctx context.Context, n enrollmentprotocol.Executor, pub ed25519.PublicKey) ([]byte, error) {
		serial := calls.Add(1) + 1
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		u, err := url.Parse("spiffe://edge.fixture/executor/" + n.ID)
		if err != nil {
			return nil, err
		}
		return x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(serial), URIs: []*url.URL{u}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, ca, pub, caKey)
	})
	i := Issuer{Enrollment: service, Signer: signer, Roots: roots, TrustDomain: "edge.fixture"}
	type issueResult struct {
		der []byte
		err error
	}
	res := make(chan issueResult, 2)
	for range 2 {
		go func() { c, err := i.Issue(ctx, creds, csr); res <- issueResult{c, err} }()
	}
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("signers never reached the barrier", ctx.Err())
		}
	}
	close(release)
	a, b := <-res, <-res
	if a.err != nil || b.err != nil || len(a.der) == 0 || !bytes.Equal(a.der, b.der) {
		t.Fatalf("concurrent issuance: %d %v; %d %v", len(a.der), a.err, len(b.der), b.err)
	}
	store, err = OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	i.Enrollment.Store = store
	i.Admit = func(context.Context, string) error { return enrollmentprotocol.ErrUnavailable }
	if got, err := i.Issue(ctx, creds, csr); len(got) != 0 || !errors.Is(err, enrollmentprotocol.ErrUnavailable) {
		t.Fatalf("certificate returned before Store commit: %d bytes, %v", len(got), err)
	}
	i.Admit = func(ctx context.Context, id string) error {
		binding, _, err := store.CertificateBinding(ctx, id)
		if err == nil && binding.Route.ID != "node-a" {
			t.Fatalf("unexpected binding: %+v", binding)
		}
		return err
	}
	got, err := i.Issue(ctx, creds, csr)
	if err != nil || calls.Load() != 2 || !bytes.Equal(got, a.der) {
		t.Fatalf("retry reissued: calls %d, error %v", calls.Load(), err)
	}
	if err := store.Revoke(ctx, centeridentity.Node{Role: centeridentity.Executor, ID: "node-a"}, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err := i.Issue(ctx, creds, csr); !errors.Is(err, enrollmentprotocol.ErrFenced) {
		t.Fatalf("retry after revocation = %v", err)
	}
}
