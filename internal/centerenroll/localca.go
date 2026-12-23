package centerenroll

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"net/url"
	"os"
	"time"

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

// LocalCA is a development-only issuance adapter loaded from PEM files. It is
// not a network service and must not be exposed as a Center forwarding API.
type LocalCA struct {
	ca  *x509.Certificate
	key ed25519.PrivateKey
	td  string
}

func LoadLocalCA(certPath, keyPath, trustDomain string) (*LocalCA, *x509.CertPool, error) {
	if trustDomain == "" {
		return nil, nil, errors.New("enrollment trust domain required")
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, err
	}
	certBlock, _ := pem.Decode(certPEM)
	keyBlock, _ := pem.Decode(keyPEM)
	if certBlock == nil || keyBlock == nil {
		return nil, nil, errors.New("enrollment CA PEM required")
	}
	ca, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil || !ca.IsCA {
		return nil, nil, errors.New("enrollment CA certificate required")
	}
	raw, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, ok := raw.(ed25519.PrivateKey)
	if !ok {
		return nil, nil, errors.New("enrollment CA must be Ed25519")
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return &LocalCA{ca: ca, key: key, td: trustDomain}, roots, nil
}

func (c *LocalCA) IssueExecutor(_ context.Context, n enrollmentprotocol.Executor, pub ed25519.PublicKey) ([]byte, error) {
	return c.issue(n.ID, "executor", pub)
}

// IssueWorker mints a development Worker leaf for fixtures. It is not an
// enrollment HTTP route; production Worker provisioning is separate.
func (c *LocalCA) IssueWorker(_ context.Context, id string, pub ed25519.PublicKey) ([]byte, error) {
	return c.issue(id, "worker", pub)
}

func (c *LocalCA) issue(id, role string, pub ed25519.PublicKey) ([]byte, error) {
	if c == nil || c.ca == nil || len(c.key) == 0 || id == "" || len(pub) == 0 {
		return nil, enrollmentprotocol.ErrUnavailable
	}
	u := &url.URL{Scheme: "spiffe", Host: c.td, Path: "/" + role + "/" + id}
	now := time.Now()
	return x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		URIs:         []*url.URL{u},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, c.ca, pub, c.key)
}
