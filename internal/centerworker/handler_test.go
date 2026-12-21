package centerworker

import (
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
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerstore"
)

func TestWorkerTurnReplacesEchoPath(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	store, err := centerstore.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	cert, leaf := testWorkerCert(t, "worker-a", 1)
	badCert, badLeaf := testWorkerCert(t, "worker-b", 2)
	execCert, execLeaf := testExecutorCert(t, "node-a", 3)
	if _, err := store.RegisterWorker(ctx, "worker-a", centeridentity.PublicKeyHash(leaf)); err != nil {
		t.Fatal(err)
	}
	auth, err := centeridentity.New(store, centeridentity.Worker, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	hub := &Hub{Identity: auth, Store: store, Timeout: 3 * time.Second}
	server := httptest.NewUnstartedServer(hub)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	roots.AddCert(badLeaf)
	roots.AddCert(execLeaf)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	defer server.Close()

	base := "wss" + strings.TrimPrefix(server.URL, "https")
	dial := func(cert tls.Certificate) *http.Client {
		t.Helper()
		h := server.Client()
		tr := h.Transport.(*http.Transport).Clone()
		tr.TLSClientConfig.Certificates = []tls.Certificate{cert}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: tr}
	}

	if err := (&Client{HTTP: dial(execCert), BaseURL: base, Turn: StubTurn}).Run(ctx); err == nil {
		t.Fatal("executor cert admitted")
	}
	if err := (&Client{HTTP: dial(badCert), BaseURL: base, Turn: StubTurn}).Run(ctx); err == nil {
		t.Fatal("unregistered worker admitted")
	}

	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	if _, err := store.CreateWorkspace(ctx, owner, "ws1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAgent(ctx, owner, "ws1", "agent", "bot"); err != nil {
		t.Fatal(err)
	}
	user, err := store.AppendMessage(ctx, owner, centerstore.ChatMessage{
		WorkspaceID: "ws1", AgentID: "agent", Kind: centerstore.ChatUser, Text: "hello",
	})
	if err != nil {
		t.Fatal(err)
	}

	clientDone := make(chan error, 1)
	go func() {
		clientDone <- (&Client{HTTP: dial(cert), BaseURL: base, Turn: func(ctx context.Context, ws, agent, text string, owner centerpolicy.Subject) (string, error) {
			if text == "fails" {
				return "", errors.New("fixture model failure")
			}
			return StubTurn(ctx, ws, agent, text, owner)
		}}).Run(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := hub.Reply(ctx, owner, user); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("reply never succeeded: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	msgs, err := store.ListMessages(ctx, owner, "ws1", "agent", 100)
	if err != nil || len(msgs) != 2 || msgs[1].Text != "worker: hello" || strings.HasPrefix(msgs[1].Text, "echo:") {
		t.Fatalf("transcript: %+v %v", msgs, err)
	}

	for _, text := range []string{"fails", "again"} {
		user, err := store.AppendMessage(ctx, owner, centerstore.ChatMessage{
			WorkspaceID: "ws1", AgentID: "agent", Kind: centerstore.ChatUser, Text: text,
		})
		if err != nil {
			t.Fatal(err)
		}
		err = hub.Reply(ctx, owner, user)
		if (text == "fails" && !errors.Is(err, ErrTurnFailed)) || (text == "again" && err != nil) {
			t.Fatalf("%q: unexpected turn result %v", text, err)
		}
	}
	msgs, err = store.ListMessages(ctx, owner, "ws1", "agent", 100)
	if err != nil || len(msgs) != 5 || msgs[4].Text != "worker: again" {
		t.Fatalf("transcript after model failure: %+v %v", msgs, err)
	}

	if _, err := store.RevokeWorker(ctx, "worker-a"); err != nil {
		t.Fatal(err)
	}
	if err := hub.Reply(ctx, owner, user); err == nil {
		t.Fatal("reply succeeded after revoke")
	}
	select {
	case <-clientDone:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not disconnect after revoke")
	}
}

func testWorkerCert(t *testing.T, id string, n int64) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	return testRoleCert(t, "worker", id, n)
}

func testExecutorCert(t *testing.T, id string, n int64) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	return testRoleCert(t, "executor", id, n)
}

func testRoleCert(t *testing.T, role, id string, n int64) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse("spiffe://edge.fixture/" + role + "/" + id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	templ := &x509.Certificate{
		SerialNumber: big.NewInt(n), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute),
		URIs: []*url.URL{u}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, templ, templ, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, c
}
