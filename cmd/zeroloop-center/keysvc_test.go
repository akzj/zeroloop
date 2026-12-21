package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centeroidc/statewire"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
)

func TestAdminKeysvcSubmitAndApprove(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires private Unix sockets")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("/tmp", "zl-keysvc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "store.sock")
	store, err := centerstore.OpenJSON(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := centerstoreunix.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sessions := new(centeroidc.MemorySessions)
	mux.Handle(statewire.Prefix, statewire.Routes(new(centeroidc.MemoryFlows), sessions))
	mux.Handle("/", centerstoreunix.Handler(store))
	backend := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go backend.Serve(l)
	defer backend.Close()

	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		issuer := "https://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/auth",
			"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks",
		})
	}))
	defer idp.Close()

	write := func(name, typ string, raw []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: raw}), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	now := time.Now()
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTpl := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTpl, ca, pub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	caKeyDER, err := x509.MarshalPKCS8PrivateKey(caKey)
	if err != nil {
		t.Fatal(err)
	}
	ports := make([]string, 4)
	for i := range ports {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = ln.Addr().String()
		ln.Close()
	}
	cert, keyPath := write("server.pem", "CERTIFICATE", serverDER), write("server-key.pem", "PRIVATE KEY", keyDER)
	caPath, caKeyPath := write("ca.pem", "CERTIFICATE", caDER), write("ca-key.pem", "PRIVATE KEY", caKeyDER)
	cfg := config{
		CenterID: "local-center", StoreSocket: path,
		Web: listenerConfig{ports[0], cert, keyPath}, Executor: listenerConfig{ports[1], cert, keyPath},
		Enrollment: listenerConfig{ports[2], cert, keyPath}, Worker: listenerConfig{ports[3], cert, keyPath},
		ExecutorCA: caPath, ExecutorDomain: "edge.fixture",
		EnrollmentCA: caPath, EnrollmentCAKey: caKeyPath,
		WebOrigin: "https://" + ports[0], OIDCIssuer: idp.URL, OIDCClientID: "fixture", OIDCSecretEnv: "ZEROLOOP_TEST_OIDC_SECRET",
		Admins: []struct {
			Issuer string `json:"issuer"`
			ID     string `json:"id"`
		}{{Issuer: idp.URL, ID: "user-a"}},
	}
	t.Setenv(cfg.OIDCSecretEnv, "fixture-only")
	hostDone := make(chan error, 1)
	go func() { hostDone <- run(ctx, cfg, idp.Client(), "") }()
	defer func() {
		cancel()
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
	}()

	roots := x509.NewCertPool()
	roots.AddCert(ca)
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		res, err := client.Get(cfg.WebOrigin + "/auth/login")
		if err == nil {
			res.Body.Close()
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(err)
		case <-time.After(15 * time.Millisecond):
		}
	}

	secret := strings.Repeat("k", 43)
	wire := statewire.NewClient(path)
	defer wire.CloseIdleConnections()
	owner := centerpolicy.Subject{Issuer: idp.URL, ID: "user-a"}
	if err := wire.Replace(ctx, [32]byte{}, sha256.Sum256([]byte(secret)), centeroidc.Session{Subject: owner, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	adminClient := &http.Client{Transport: tr, Timeout: 5 * time.Second, Jar: cookieJar(cfg.WebOrigin, secret)}

	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	var sealRecipient [32]byte
	if _, err := rand.Read(sealRecipient[:]); err != nil {
		t.Fatal(err)
	}
	sealed, err := centersecret.Seal(master, sealRecipient, []byte("SECRET-LOG-LINE"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutSealed(ctx, "job-1-logs", sealed); err != nil {
		t.Fatal(err)
	}

	var recipient [32]byte
	recipient[0] = 7
	submitBody, _ := json.Marshal(map[string]any{
		"ticket_id": "t1", "job_id": "job-1", "node_id": "node-a",
		"recipient_pub": recipient[:], "actor": "node-a", "logs_ref": "job-1-logs",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.WebOrigin+"/v1/admin/keysvc/submit", bytes.NewReader(submitBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := adminClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("submit: %d", res.StatusCode)
	}

	pendingReq, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.WebOrigin+"/v1/admin/keysvc/pending", nil)
	if err != nil {
		t.Fatal(err)
	}
	pendingRes, err := adminClient.Do(pendingReq)
	if err != nil {
		t.Fatal(err)
	}
	pendingBody, _ := io.ReadAll(io.LimitReader(pendingRes.Body, 1<<20))
	pendingRes.Body.Close()
	if pendingRes.StatusCode != http.StatusOK {
		t.Fatalf("pending: %d %s", pendingRes.StatusCode, pendingBody)
	}
	var pending []struct {
		TicketID string `json:"ticket_id"`
		LogsRef  string `json:"logs_ref"`
	}
	if json.Unmarshal(pendingBody, &pending) != nil || len(pending) != 1 || pending[0].TicketID != "t1" || pending[0].LogsRef != "job-1-logs" {
		t.Fatalf("pending body: %s", pendingBody)
	}

	approveBody := []byte(`{"ticket_id":"t1"}`)
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, cfg.WebOrigin+"/v1/admin/keysvc/approve", bytes.NewReader(approveBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err = adminClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("approve: %d %s", res.StatusCode, data)
	}
	var rel struct {
		TicketID   string `json:"ticket_id"`
		WrappedKey []byte `json:"wrapped_key"`
		ApprovedBy string `json:"approved_by"`
		LogsRef    string `json:"logs_ref"`
	}
	if json.Unmarshal(data, &rel) != nil || rel.TicketID != "t1" || rel.ApprovedBy != "user-a" ||
		rel.LogsRef != "job-1-logs" || !bytes.Equal(rel.WrappedKey, sealed.WrappedKey) {
		t.Fatalf("release: %s", data)
	}
	if bytes.Contains(data, []byte("SECRET-LOG-LINE")) {
		t.Fatal("plaintext log leaked into approve response")
	}
}
