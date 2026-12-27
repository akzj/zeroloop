package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

func TestJoinInstallsLocalIdentity(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	roots := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	pk, _ := x509.MarshalPKIXPublicKey(pub)
	public := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pk})
	uri, _ := url.Parse("spiffe://example.test/executor/fixture")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		csr, err := x509.ParseCertificateRequest(data)
		if err != nil || csr.CheckSignature() != nil {
			http.Error(w, "bad CSR", 400)
			return
		}
		leaf, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2), URIs: []*url.URL{uri}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, ca, csr.PublicKey, key)
		if err != nil {
			t.Error(err)
			return
		}
		_ = json.NewEncoder(w).Encode(enrollmentprotocol.JoinBundle{Certificate: leaf, Center: "https://center.fixture", CenterCA: roots, RenewalCA: roots, NodeCA: roots, BindingRoot: public, Workers: map[string][]byte{"worker": public}})
	}))
	defer server.Close()
	endpoint := server.URL + "/zeroloop/v1/" + rand.Text()
	dir := filepath.Join(t.TempDir(), "install")
	var log bytes.Buffer
	if err := joinExecutor(t.Context(), server.Client(), endpoint, dir, &log); err != nil {
		t.Fatal(err)
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "certificate.pem"), filepath.Join(dir, "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(log.Bytes(), []byte(enrollmentprotocol.JoinFingerprint(cert.Leaf.RawSubjectPublicKeyInfo))) {
		t.Fatal("fingerprint not shown")
	}
	for _, name := range []string{"key.pem", "current.key", "workers.json", "connection.json", "certificate.pem"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm()&0077 != 0 {
			t.Fatalf("unsafe or missing %s: %v", name, err)
		}
	}
	if err := joinExecutor(t.Context(), server.Client(), endpoint, dir, &log); err == nil {
		t.Fatal("replaced identity")
	}
}
