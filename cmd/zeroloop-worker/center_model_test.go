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
	"sync"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/centeridentity"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent"
	workerclient "github.com/akzj/zeroloop/internal/workeragent/centerworker"
)

func TestWorkerAcceptsOtherAgentsWhileModelIsBusy(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient")
	slow := make(chan struct{})
	release := make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	fast := make(chan struct{})
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "path", 404)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "slow input") {
			select {
			case <-slow:
			default:
				close(slow)
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		} else {
			select {
			case <-fast:
			default:
				close(fast)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"model-ok","tool_calls":[{"type":"function","id":"call_1","function":{"name":"wait","arguments":"{\"intent\":\"Wait for input\"}"}}]}}]}`)
	}))
	defer model.Close()
	defer unblock.Do(func() { close(release) })
	modelCA := filepath.Join(t.TempDir(), "model-ca.pem")
	if err := os.WriteFile(modelCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: model.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	store, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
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
	hub := &centerworker.Hub{Identity: auth}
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
		done <- (&workerclient.Client{
			HTTP: &http.Client{Transport: tr}, BaseURL: base,
			Post: sess.Post,
		}).Run(ctx)
	}()

	for !hub.Connected("worker-a") {
		select {
		case <-ctx.Done():
			t.Fatal("worker did not attach")
		case <-time.After(time.Millisecond):
		}
	}
	var workspaceSeq uint64
	post := func(msg storeprotocol.ChatMessage) {
		postCtx, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		workspaceSeq++
		event := storeprotocol.ChatDelivery(msg)
		event.WorkspaceSeq, event.AgentSeq = workspaceSeq, 1
		if ack, err := hub.Deliver(postCtx, "worker-a", []storeprotocol.InboxDelivery{event}); err != nil || ack != workspaceSeq {
			t.Fatalf("delivery ACK %d: %v", ack, err)
		}
	}
	post(storeprotocol.ChatMessage{ID: "event-a", WorkspaceID: "ws1", AgentID: "slow", Kind: storeprotocol.ChatUser, Text: "slow input"})
	select {
	case <-slow:
	case <-ctx.Done():
		t.Fatal("slow Agent did not start")
	}
	post(storeprotocol.ChatMessage{ID: "event-b", WorkspaceID: "ws1", AgentID: "fast", Kind: storeprotocol.ChatUser, Text: "fast input", FromAgent: "peer"})

	select {
	case <-fast:
	case <-ctx.Done():
		t.Fatal("fast Agent waited for slow Agent")
	}
	unblock.Do(func() { close(release) })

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
