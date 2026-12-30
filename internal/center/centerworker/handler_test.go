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

	workerclient "github.com/akzj/zeroloop/internal/workeragent/centerworker"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/pkg/rpc"
	"github.com/akzj/zeroloop/protocol"
)

func TestWorkerDeliveryAcknowledgesMailboxWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	store, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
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
	hub := &Hub{Identity: auth}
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

	if err := (&workerclient.Client{HTTP: dial(execCert), BaseURL: base, Post: func(context.Context, centerprotocol.InboxDelivery) error { return nil }}).Run(ctx); err == nil {
		t.Fatal("executor cert admitted")
	}
	if err := (&workerclient.Client{HTTP: dial(badCert), BaseURL: base, Post: func(context.Context, centerprotocol.InboxDelivery) error { return nil }}).Run(ctx); err == nil {
		t.Fatal("unregistered worker admitted")
	}

	delivered := make(chan centerprotocol.InboxDelivery, 2)
	hold := make(chan struct{})
	control := func(ctx context.Context, _ protocol.AgentRef, _ string) protocol.AgentSnapshot {
		select {
		case <-hold:
		case <-ctx.Done():
		}
		return protocol.AgentSnapshot{}
	}
	clientCtx, stop := context.WithCancel(ctx)
	defer stop()
	clientDone := make(chan error, 1)
	go func() {
		clientDone <- (&workerclient.Client{HTTP: dial(cert), BaseURL: base, Control: control, Post: func(_ context.Context, msg centerprotocol.InboxDelivery) error {
			delivered <- msg
			return nil
		}}).Run(clientCtx)
	}()
	for !hub.Connected("worker-a") {
		select {
		case <-ctx.Done():
			t.Fatal("worker did not attach")
		case <-time.After(time.Millisecond):
		}
	}
	t.Run("queue saturation", func(t *testing.T) {
		// One running call and eight queued. Keep below the Hub limit of 16.
		results := make(chan error, 10)
		for range 10 {
			go func() {
				_, err := hub.Control(ctx, "worker-a", "ws1", []protocol.AgentID{"agent"}, "status")
				results <- err
			}()
		}
		first := <-results
		close(hold)
		if !errors.Is(first, rpc.ErrBusy) {
			t.Errorf("expected busy before release, got %v", first)
		}
		for range 9 {
			if err := <-results; err != nil && !errors.Is(err, rpc.ErrBusy) {
				t.Error(err)
			}
		}
	})
	user := storeprotocol.ChatMessage{ID: "event-1", Kind: storeprotocol.ChatUser, WorkspaceID: "ws1", AgentID: "agent", Text: "hello"}
	first := storeprotocol.ChatDelivery(user)
	first.WorkspaceSeq, first.AgentSeq = 1, 1
	user.ID, user.AgentID = "event-2", "other"
	second := storeprotocol.ChatDelivery(user)
	second.WorkspaceSeq, second.AgentSeq = 2, 1
	batch := []centerprotocol.InboxDelivery{first, second}
	if ack, err := hub.Deliver(ctx, "worker-a", batch); err != nil || ack != 2 {
		t.Fatalf("batch ACK %d: %v", ack, err)
	}
	if got := <-delivered; got.Event.ID != first.Event.ID {
		t.Fatalf("delivered %v", got)
	}

	if got := <-delivered; got.Event.ID != second.Event.ID {
		t.Fatalf("second delivery %v", got)
	}
	if _, err := store.RegisterWorker(ctx, "worker-b", centeridentity.PublicKeyHash(badLeaf)); err != nil {
		t.Fatal(err)
	}
	failed := errors.New("mailbox write failed")
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- (&workerclient.Client{HTTP: dial(badCert), BaseURL: base, Control: control, Post: func(_ context.Context, msg centerprotocol.InboxDelivery) error {
			if msg.WorkspaceSeq == 2 {
				return failed
			}
			return nil
		}}).Run(ctx)
	}()
	for !hub.Connected("worker-b") {
		select {
		case <-ctx.Done():
			t.Fatal("second worker did not attach")
		case <-time.After(time.Millisecond):
		}
	}
	if !hub.Connected("worker-a") {
		t.Fatal("second connection displaced first worker")
	}
	if ack, err := hub.Deliver(ctx, "worker-b", batch); err != nil || ack != 1 {
		t.Fatalf("partial ACK %d: %v", ack, err)
	}
	if err := <-secondDone; !errors.Is(err, failed) {
		t.Fatalf("second worker error: %v", err)
	}

	if _, err := store.RevokeWorker(ctx, "worker-a"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-clientDone:
	case <-time.After(3 * time.Second):
		t.Fatal("idle worker did not disconnect after revoke")
	}
	if _, err := hub.Deliver(ctx, "worker-a", batch); !errors.Is(err, ErrNoWorker) {
		t.Fatalf("delivery after revoke: %v", err)
	}
	if err := (&workerclient.Client{HTTP: dial(cert), BaseURL: base, Post: func(context.Context, centerprotocol.InboxDelivery) error { return nil }}).Run(ctx); err == nil {
		t.Fatal("revoked worker admitted on reconnect")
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
