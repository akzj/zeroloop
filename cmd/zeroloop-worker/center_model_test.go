package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerworker"
	"github.com/akzj/zeroloop/internal/workeragent"
)

func TestCenterTurnUsesModelSession(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient")
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "path", 404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"model-ok","tool_calls":[{"type":"function","id":"call_1","function":{"name":"wait","arguments":"{}"}}]}}]}`)
	}))
	defer model.Close()
	modelCA := filepath.Join(t.TempDir(), "model-ca.pem")
	if err := os.WriteFile(modelCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: model.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	store, err := centerstore.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	cert, leaf := testWorkerLeaf(t, "worker-a")
	if _, err := store.RegisterWorker(ctx, "worker-a", centeridentity.PublicKeyHash(leaf)); err != nil {
		t.Fatal(err)
	}
	auth, err := centeridentity.New(store, centeridentity.Worker, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	hub := &centerworker.Hub{Identity: auth, Store: store, Timeout: 10 * time.Second}
	server := httptest.NewUnstartedServer(hub)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	defer server.Close()

	sess, err := workeragent.Open(ctx, workeragent.Config{
		Provider: "chat", BaseURL: model.URL + "/v1", Model: "fixture", CAFile: modelCA, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	h := server.Client()
	tr := h.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.Certificates = []tls.Certificate{cert}
	defer tr.CloseIdleConnections()
	base := "wss" + strings.TrimPrefix(server.URL, "https")
	done := make(chan error, 1)
	go func() {
		done <- (&centerworker.Client{
			HTTP: &http.Client{Transport: tr}, BaseURL: base,
			Turn: func(ctx context.Context, ws, agent, text string, owner centerpolicy.Subject) (string, error) {
				return sess.Turn(ctx, ws, agent, text, owner)
			},
		}).Run(ctx)
	}()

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
	deadline := time.Now().Add(3 * time.Second)
	for {
		if err := hub.Reply(ctx, owner, user); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("reply: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	msgs, err := store.ListMessages(ctx, owner, "ws1", "agent", 100)
	if err != nil || len(msgs) != 2 || msgs[1].Text != "model-ok" {
		t.Fatalf("transcript: %+v %v", msgs, err)
	}
	if strings.HasPrefix(msgs[1].Text, "worker:") || strings.HasPrefix(msgs[1].Text, "echo:") {
		t.Fatalf("stub leaked: %q", msgs[1].Text)
	}
	cancel()
	<-done
}

func testWorkerLeaf(t *testing.T, id string) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse("spiffe://edge.fixture/worker/" + id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	templ := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute),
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
