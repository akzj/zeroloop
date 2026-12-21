package centeridentity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"net/url"
	"testing"
	"time"
)

type lookup func(context.Context, Node) (Binding, error)

func (f lookup) Binding(ctx context.Context, n Node) (Binding, error) { return f(ctx, n) }

func TestVerifiedNodeRequiresIndependentBindingAndRechecks(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	root := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, root, root, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	root, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	leaf := func(raw string) tls.ConnectionState {
		t.Helper()
		id, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		p, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		c := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute), URIs: []*url.URL{id}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
		der, err := x509.CreateCertificate(rand.Reader, c, root, p, key)
		if err != nil {
			t.Fatal(err)
		}
		c, err = x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		verified, err := c.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
		if err != nil {
			t.Fatal(err)
		}
		return tls.ConnectionState{PeerCertificates: []*x509.Certificate{c}, VerifiedChains: verified}
	}
	ctx := t.Context()
	const uri = "spiffe://edge.fixture/executor/node-a"
	state := leaf(uri)
	binding := Binding{Node: Node{Executor, "node-a"}, Enabled: true, PublicKeyHash: PublicKeyHash(state.PeerCertificates[0])}
	var registryErr error
	a, err := New(lookup(func(_ context.Context, _ Node) (Binding, error) { return binding, registryErr }), Executor, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	principal, err := a.Verify(ctx, state)
	if err != nil || principal.Node() != binding.Node {
		t.Fatalf("valid identity: %+v, %v", principal.Node(), err)
	}
	for name, state := range map[string]tls.ConnectionState{
		"no verified leaf":   {PeerCertificates: state.PeerCertificates},
		"other key same SAN": leaf(uri),
		"worker role":        leaf("spiffe://edge.fixture/worker/node-a"),
		"other node":         leaf("spiffe://edge.fixture/executor/node-b"),
		"other domain":       leaf("spiffe://other.fixture/executor/node-a"),
		"noncanonical":       leaf("spiffe://edge.fixture/executor/%6eode-a"),
	} {
		if _, err := a.Verify(ctx, state); !errors.Is(err, ErrDenied) {
			t.Errorf("%s not rejected: %v", name, err)
		}
	}
	binding.Enabled = false
	if err := a.Recheck(ctx, principal); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked connection: %v", err)
	}
	binding.Enabled = true
	registryErr = errors.New("fixture unavailable")
	if err := a.Recheck(ctx, principal); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unavailable registry: %v", err)
	}
	principal.notAfter = time.Now().Add(-time.Second)
	if err := a.Recheck(ctx, principal); !errors.Is(err, ErrDenied) {
		t.Fatalf("expired connection: %v", err)
	}
}
