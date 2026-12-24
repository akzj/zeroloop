package rpc

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/storeclient"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/centernotifyunix"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestRestrictedNetworkServices(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const (
		uriA       = "spiffe://fixture/center/a"
		uriB       = "spiffe://fixture/center/b"
		hostStore  = "store.fixture.invalid"
		hostNotify = "notify.fixture.invalid"
	)
	server := makeIssuer(t, 1)
	clients := makeIssuer(t, 2)
	start := func(name string, h http.Handler) *httptest.Server {
		t.Helper()
		cert := server.leaf(t, 10, x509.ExtKeyUsageServerAuth, name, "")
		config, err := centerservicetls.ServerConfig(cert, clients.roots, []string{uriA, uriB})
		if err != nil {
			t.Fatal(err)
		}
		s := httptest.NewUnstartedServer(h)
		s.TLS = config
		s.Config.ErrorLog = log.New(io.Discard, "", 0)
		s.StartTLS()
		t.Cleanup(s.Close)
		return s
	}
	client := func(name string, cert tls.Certificate) *http.Client {
		t.Helper()
		h, err := centerservicetls.Client(cert, server.roots, name, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.CloseIdleConnections)
		return h
	}
	aCert := clients.leaf(t, 11, x509.ExtKeyUsageClientAuth, "", uriA)
	bCert := clients.leaf(t, 12, x509.ExtKeyUsageClientAuth, "", uriB)
	store, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RegisterExecutor(ctx, "operator", "node-a", "db"); err != nil {
		t.Fatal(err)
	}
	ss := start(hostStore, NetworkHandler(store, map[string]string{uriA: "a", uriB: "b"}))
	// Notify has an independently narrower application allowlist than Store.
	ns := start(hostNotify, centernotifyunix.Protect(centernotifyunix.Handler(), centerservicetls.Config{Peers: map[string]string{uriA: "a"}}))
	aHTTP := client(hostStore, aCert)
	bHTTP := client(hostStore, bCert)
	a, err := storeclient.NetworkClient(ss.URL, aHTTP)
	if err != nil {
		t.Fatal(err)
	}
	b, err := storeclient.NetworkClient(ss.URL, bHTTP)
	if err != nil {
		t.Fatal(err)
	}
	session, err := a.Attach(ctx, "node-a", "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Attach(ctx, "node-a", "a"); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("false Center ID: %v", err)
	}
	if _, err := b.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch"}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("foreign session: %v", err)
	}
	if err := b.Detach(ctx, session); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("foreign detach: %v", err)
	}
	post := func(h *http.Client, base, path, payload string, want int) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewBufferString(payload))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("X-Center-ID", "a")
		resp, err := h.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s = %d, want %d", path, resp.StatusCode, want)
		}
	}
	for _, path := range []string{"register", "revoke", "deregister", "audit", "lookup", "resolve", "replace-policy", "execution-policy", "change-policy-grant", "change-policy-delegation", "agent-executor-access", "set-agent-executor-access", "create-invite", "redeem-invite", "publish-certificate", "create-workspace", "list-workspaces", "create-agent", "list-agents", "append-message", "list-messages", "register-worker", "revoke-worker", "lookup-worker", "put-envelope", "get-envelope", "submit", "pending", "claim", "check-offer", "put-sealed", "get-sealed", "list-jobs-for-user"} {
		post(aHTTP, ss.URL, "/v1/"+path, `{"ID":"node-a","Actor":"operator"}`, http.StatusNotFound)
	}
	post(aHTTP, ss.URL, "/v1/auth/session-replace", `{}`, http.StatusNotFound)
	if _, err := store.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: "one", ExecutorID: "node-a", ContentRef: "opaque", Authorization: storetest.Grant(t, store, "node-a")})); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Finish(ctx, session, "one", "dispatch", storeprotocol.Result{}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("foreign result: %v", err)
	}
	if _, err := a.Finish(ctx, session, "one", "dispatch", storeprotocol.Result{ExitCode: 7}); err != nil {
		t.Fatal(err)
	}
	if node, err := store.LookupExecutor(ctx, "node-a"); err != nil || node.State != storeprotocol.Active {
		t.Fatalf("admin state %+v, %v", node, err)
	}
	post(client(hostNotify, bCert), ns.URL, "/v1/hints", `{"ExecutorID":"node-a"}`, http.StatusForbidden)
	n, err := centernotifyunix.NetworkClient(ns.URL, client(hostNotify, aCert))
	if err != nil {
		t.Fatal(err)
	}
	hints := n.Watch(ctx)
	for {
		n.Hint(centerprotocol.DispatchHint{ExecutorID: "node-a"})
		select {
		case hint := <-hints:
			if hint.ExecutorID != "node-a" {
				t.Fatalf("hint %+v", hint)
			}
			return
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

type issuer struct {
	ca    *x509.Certificate
	key   ed25519.PrivateKey
	roots *x509.CertPool
}

func makeIssuer(t *testing.T, n int64) issuer {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := template(n)
	cert.IsCA = true
	cert.BasicConstraintsValid = true
	cert.KeyUsage = x509.KeyUsageCertSign
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	p := x509.NewCertPool()
	p.AddCert(parsed)
	return issuer{parsed, key, p}
}

func (i issuer) leaf(t *testing.T, n int64, usage x509.ExtKeyUsage, name, identity string) tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := template(n)
	cert.KeyUsage = x509.KeyUsageDigitalSignature
	cert.ExtKeyUsage = []x509.ExtKeyUsage{usage}
	if name != "" {
		cert.DNSNames = []string{name}
	}
	if identity != "" {
		u, err := url.Parse(identity)
		if err != nil {
			t.Fatal(err)
		}
		cert.URIs = []*url.URL{u}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, i.ca, pub, i.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func template(serial int64) *x509.Certificate {
	now := time.Now()
	return &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour)}
}
