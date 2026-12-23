package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestWorkerRedeemWritesCreds(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	store, err := storeimpl.OpenJSON(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	caPath, caKeyPath := writeTestCA(t, dir)
	local, roots, err := centerenroll.LoadLocalCA(caPath, caKeyPath, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	issuer := centerenroll.Issuer{
		Admit: func(context.Context, string) error {
			if attempts.Add(1) == 1 {
				return storeprotocol.ErrUnavailable
			}
			return nil
		},
		Enrollment:  centerenroll.Service{Store: store},
		Signer:      local,
		Roots:       roots,
		TrustDomain: "edge.fixture",
	}
	creds, err := issuer.Enrollment.InviteWorker(ctx, "admin", "worker-redeem", time.Now().Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal(err)
	}
	caBlock, _ := pem.Decode(caPEM)
	caCert, err := x509.ParseCertificate(caBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	caKeyPEM, err := os.ReadFile(caKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	keyBlock, _ := pem.Decode(caKeyPEM)
	caKeyRaw, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	caKey := caKeyRaw.(ed25519.PrivateKey)

	srv := httptest.NewUnstartedServer(issuer.RedemptionHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{testServerCert(t, caCert, caKey)}}
	srv.StartTLS()
	defer srv.Close()

	outDir := filepath.Join(dir, "out")
	var stderr bytes.Buffer
	args := []string{
		"-enroll-url", srv.URL,
		"-ca", caPath,
		"-invite-id", creds.ID,
		"-token", creds.Token,
		"-out-dir", outDir,
	}
	if code := runRedeem(ctx, args, &stderr); code == 0 {
		t.Fatal("redeem succeeded while Store was unavailable")
	}
	if _, err := os.Stat(filepath.Join(outDir, "certificate.pem")); !os.IsNotExist(err) {
		t.Fatalf("certificate written before Store commit: %v", err)
	}
	stderr.Reset()
	code := runRedeem(ctx, args, &stderr)
	if code != 0 {
		t.Fatalf("redeem exit %d: %s", code, stderr.String())
	}
	for _, name := range []string{"certificate.pem", "key.pem", "sign-key.pem"} {
		if _, err := os.Stat(filepath.Join(outDir, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	worker, err := store.LookupWorker(ctx, "worker-redeem")
	if err != nil || worker.State != storeprotocol.WorkerActive {
		t.Fatalf("worker: %+v %v", worker, err)
	}
	code = runRedeem(ctx, []string{
		"-enroll-url", srv.URL, "-ca", caPath,
		"-invite-id", creds.ID, "-token", creds.Token,
		"-out-dir", filepath.Join(dir, "out2"),
	}, &stderr)
	if code == 0 {
		t.Fatal("second redeem with new keys should fail")
	}
}

func TestWorkerRedeemUsage(t *testing.T) {
	if code := run(t.Context(), []string{"redeem"}, io.Discard); code != 2 {
		t.Fatalf("redeem without flags: %d", code)
	}
	if code := run(t.Context(), []string{"redeem", "-h"}, io.Discard); code != 0 {
		t.Fatalf("redeem help: %d", code)
	}
}

func writeTestCA(t *testing.T, dir string) (certPath, keyPath string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath = filepath.Join(dir, "ca.pem")
	keyPath = filepath.Join(dir, "ca-key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func testServerCert(t *testing.T, ca *x509.Certificate, caKey ed25519.PrivateKey) tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, DNSNames: []string{"127.0.0.1"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, pub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}
