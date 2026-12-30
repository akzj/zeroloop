package noderenewal

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	centerws "github.com/akzj/zeroloop/internal/center/centerexecutor"
	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/centerworker"
	"github.com/akzj/zeroloop/protocol"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type renewalRegistry struct {
	binding centeridentity.Binding
	revoked atomic.Bool
	offline atomic.Bool
}

func (r *renewalRegistry) Binding(_ context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	if r.offline.Load() {
		return centeridentity.Binding{}, errors.New("store offline")
	}
	b := r.binding
	b.Enabled = !r.revoked.Load() && node == b.Node
	return b, nil
}

type testRenewalPKI struct {
	ca     *x509.Certificate
	key    ed25519.PrivateKey
	roots  *x509.CertPool
	now    time.Time
	serial atomic.Int64
	issued atomic.Int64
}

func newTestRenewalPKI(t *testing.T) *testRenewalPKI {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return &testRenewalPKI{ca: ca, key: key, roots: roots, now: now}
}

func (p *testRenewalPKI) leaf(role, id string, pub ed25519.PublicKey, start, end time.Time) ([]byte, error) {
	return x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(1 + p.serial.Add(1)), NotBefore: start, NotAfter: end,
		URIs:     []*url.URL{{Scheme: "spiffe", Host: "renewal.test", Path: "/" + role + "/" + id}},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, p.ca, pub, p.key)
}

func (p *testRenewalPKI) IssueExecutor(_ context.Context, node enrollmentprotocol.Executor, pub ed25519.PublicKey) ([]byte, error) {
	p.issued.Add(1)
	return p.leaf("executor", node.ID, pub, p.now.Add(-time.Second), p.now.Add(time.Hour))
}

func (p *testRenewalPKI) IssueWorker(_ context.Context, id string, pub ed25519.PublicKey) ([]byte, error) {
	// Keep the first replacement inside its renewal window for a second rotation.
	if p.issued.Add(1) == 1 {
		return p.leaf("worker", id, pub, p.now.Add(-5*time.Minute), p.now.Add(time.Minute))
	}
	return p.leaf("worker", id, pub, p.now.Add(-time.Second), p.now.Add(time.Hour))
}

func TestWorkerRenewalDuringInboxDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	dir := t.TempDir()
	pki := newTestRenewalPKI(t)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	old := testRenewalLeaf(t, pki, "worker", key, pki.now.Add(30*time.Second))
	registry := &renewalRegistry{binding: centeridentity.Binding{
		Node: centeridentity.Node{Role: centeridentity.Worker, ID: "node-a"}, PublicKeyHash: centeridentity.PublicKeyHash(old.Leaf),
	}}
	renewal, err := centerenroll.NewRenewal(filepath.Join(dir, "renewals.json"), registry, pki, pki.roots, "renewal.test")
	if err != nil {
		t.Fatal(err)
	}
	enrollment := httptest.NewUnstartedServer((centerenroll.Issuer{Renewal: renewal}).RedemptionHandler())
	enrollment.TLS = &tls.Config{ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: pki.roots}
	enrollment.StartTLS()
	defer enrollment.Close()
	opts := Options{enrollment.URL, filepath.Join(dir, "server.pem"), filepath.Join(dir, "ca.pem")}
	renewalPEM(t, opts.serverCA, "CERTIFICATE", enrollment.Certificate().Raw)
	renewalPEM(t, opts.nodeCA, "CERTIFICATE", pki.ca.Raw)
	manager, err := New(opts, centeridentity.Worker, filepath.Join(dir, "certificate.pem"), old)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.http.CloseIdleConnections()
	var connections atomic.Uint64
	receipts := make(chan uint64, 3)
	center := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{centerprotocol.WorkerSubprotocol}})
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		seq := connections.Add(1)
		if !r.TLS.PeerCertificates[0].Equal(manager.current.Load().cert.Leaf) || seq > 3 {
			t.Errorf("unexpected Worker handshake %d", seq)
			return
		}
		msg := centerprotocol.InboxDelivery{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"},
			Event: protocol.Event{ID: strconv.FormatUint(seq, 10), WorkspaceSeq: seq, AgentSeq: seq}}
		frame, err := centerprotocol.WorkerMessage("request", centerprotocol.InboxMethod, seq, []centerprotocol.InboxDelivery{msg})
		if err != nil {
			t.Error(err)
			return
		}
		if err := wsjson.Write(ctx, conn, frame); err != nil {
			t.Error(err)
			return
		}
		var ack centerprotocol.WorkerReceipt
		var reply centerprotocol.WorkerFrame
		if err := wsjson.Read(ctx, conn, &reply); err != nil {
			t.Error(err)
			return
		}
		if reply.ID != seq || reply.Kind != "response" || reply.Method != centerprotocol.InboxMethod || json.Unmarshal(reply.Payload, &ack) != nil {
			t.Error("invalid receipt")
			return
		}
		receipts <- ack.Through
		// Only the Worker can initiate the reconnect.
		_, _, _ = conn.Read(ctx)
	}))
	center.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pki.roots}
	center.StartTLS()
	defer center.Close()
	transport := center.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.GetClientCertificate = manager.ClientCertificate
	defer transport.CloseIdleConnections()
	client := centerworker.Client{HTTP: &http.Client{Transport: transport}, BaseURL: center.URL, CertificateChanged: manager.Changed,
		Post: func(ctx context.Context, msg centerprotocol.InboxDelivery) error {
			if msg.WorkspaceSeq <= 2 {
				return manager.renew(ctx)
			}
			return nil
		},
	}
	done := make(chan error, 1)
	go func() { done <- client.RunUntilStopped(ctx) }()
	for want := uint64(1); want <= 3; want++ {
		select {
		case got := <-receipts:
			if got != want {
				t.Fatalf("receipt %d, want %d", got, want)
			}
		case err := <-done:
			t.Fatalf("Worker stopped during rotation: %v", err)
		case <-ctx.Done():
			t.Fatalf("missing receipt %d", want)
		}
	}
	if pki.issued.Load() != 2 {
		t.Fatal("expected two Worker certificates")
	}
	registry.revoked.Store(true)
	retry, err := New(opts, centeridentity.Worker, manager.path, old)
	if err != nil {
		t.Fatal(err)
	}
	defer retry.http.CloseIdleConnections()
	if err := retry.renew(ctx); err == nil {
		t.Fatal("revoked Worker retrieved a cached renewal")
	}
	cancel()
	<-done
}

func testRenewalLeaf(t *testing.T, pki *testRenewalPKI, role string, key ed25519.PrivateKey, expires time.Time) tls.Certificate {
	t.Helper()
	der, err := pki.leaf(role, "node-a", key.Public().(ed25519.PublicKey), pki.now.Add(-2*time.Minute), expires)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func renewalPEM(t *testing.T, path, kind string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCertificateRenewalAndDrainOverMTLS(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	pki := newTestRenewalPKI(t)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	old := testRenewalLeaf(t, pki, "executor", key, pki.now.Add(30*time.Second))
	registry := &renewalRegistry{binding: centeridentity.Binding{
		Node: centeridentity.Node{Role: centeridentity.Executor, ID: "node-a"}, PublicKeyHash: centeridentity.PublicKeyHash(old.Leaf),
	}}
	records := filepath.Join(dir, "renewals.json")
	makeHandler := func() http.Handler {
		t.Helper()
		renewal, err := centerenroll.NewRenewal(records, registry, pki, pki.roots, "renewal.test")
		if err != nil {
			t.Fatal(err)
		}
		return (centerenroll.Issuer{Renewal: renewal}).RedemptionHandler()
	}
	type renewalHandler struct{ http.Handler }
	var handler atomic.Pointer[renewalHandler]
	handler.Store(&renewalHandler{makeHandler()})
	enrollment := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.Load().ServeHTTP(w, r)
	}))
	enrollment.TLS = &tls.Config{ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: pki.roots}
	enrollment.StartTLS()
	defer enrollment.Close()

	certPath := filepath.Join(dir, "certificate.pem")
	keyPath := filepath.Join(dir, "key.pem")
	serverCA := filepath.Join(dir, "server.pem")
	nodeCA := filepath.Join(dir, "node.pem")
	rawKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	renewalPEM(t, certPath, "CERTIFICATE", old.Leaf.Raw)
	renewalPEM(t, keyPath, "PRIVATE KEY", rawKey)
	renewalPEM(t, serverCA, "CERTIFICATE", enrollment.Certificate().Raw)
	renewalPEM(t, nodeCA, "CERTIFICATE", pki.ca.Raw)
	manager, err := New(Options{enrollment.URL, serverCA, nodeCA}, centeridentity.Executor, certPath, old)
	if err != nil {
		t.Fatal(err)
	}

	request := func(cert *tls.Certificate, signingKey ed25519.PrivateKey) ([]byte, error) {
		t.Helper()
		transport := enrollment.Client().Transport.(*http.Transport).Clone()
		if cert != nil {
			transport.TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cert, nil }
		}
		defer transport.CloseIdleConnections()
		csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, signingKey)
		if err != nil {
			t.Fatal(err)
		}
		var result enrollmentprotocol.RedemptionResponse
		err = edgeauth.Call(ctx, &http.Client{Transport: transport}, manager.endpoint, enrollmentprotocol.RenewalRequest{CSR: csr}, &result)
		return result.Certificate, err
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	worker := testRenewalLeaf(t, pki, "worker", key, pki.now.Add(time.Minute))
	expired := testRenewalLeaf(t, pki, "executor", key, pki.now.Add(-time.Second))
	for _, test := range []struct {
		cert       *tls.Certificate
		signingKey ed25519.PrivateKey
	}{
		{nil, key}, {&old, other}, {&worker, key}, {&expired, key},
	} {
		if _, err := request(test.cert, test.signingKey); err == nil {
			t.Fatal("accepted invalid renewal")
		}
	}
	registry.offline.Store(true)
	if _, err := request(&old, key); err == nil {
		t.Fatal("accepted renewal while Store unavailable")
	}
	registry.offline.Store(false)

	s, err := store.OpenJSON(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	identity, err := centeridentity.New(registry, centeridentity.Executor, "renewal.test")
	if err != nil {
		t.Fatal(err)
	}
	wsHandler := centerws.Handler{Identity: identity, Scheduler: centerschedule.Scheduler{CenterID: "center-a", Store: s},
		ReconcileInterval: 10 * time.Millisecond}
	handshakes := make(chan string, 2)
	sessionClosed := make(chan struct{}, 2)
	center := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { sessionClosed <- struct{}{} }()
		handshakes <- r.TLS.PeerCertificates[0].SerialNumber.String()
		wsHandler.ServeHTTP(w, r)
	}))
	center.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pki.roots}
	center.StartTLS()
	defer center.Close()
	transport := center.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.GetClientCertificate = manager.ClientCertificate
	defer transport.CloseIdleConnections()

	started, release := make(chan struct{}), make(chan struct{})
	var executions atomic.Int64
	client := &centerexecutor.Client{Dial: centerexecutor.WebSocketDialer(&http.Client{Transport: transport}, center.URL),
		Verify: func(centertask.Payload, []byte) error { return nil },
		Execute: func(ctx context.Context, offer centerexecutor.Offer, _ centertask.Payload) (centerprotocol.Result, error) {
			executions.Add(1)
			if offer.JobID == "job-a" {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
					return centerprotocol.Result{}, ctx.Err()
				}
			}
			return centerprotocol.Result{}, nil
		},
	}
	auth := storetest.Grant(t, s, "node-a")
	submit := func(id string) {
		t.Helper()
		content := "opaque-" + id
		submission := storetest.Submission(storeprotocol.JobSpec{ID: id, ExecutorID: "node-a", ContentRef: content, Authorization: auth})
		signed, err := centertask.MarshalEnvelope(centertask.NewEnvelope(centertask.Payload{
			JobID: id, WorkerID: "worker", TargetID: "node-a", Purpose: content, Permission: content,
			Version: centertask.VersionShellV1, ExpiresAt: time.Now().Add(time.Minute),
		}, []byte("fixture signature")))
		if err != nil {
			t.Fatal(err)
		}
		submission.Envelope = signed
		_, err = s.SubmitSealedJob(ctx, submission)
		if err != nil {
			t.Fatal(err)
		}
	}
	submit("job-a")
	finished := make(chan error, 1)
	go func() { finished <- client.RunWithDrain(ctx, manager.current.Load().changed) }()
	select {
	case <-started:
	case err := <-finished:
		t.Fatalf("first session exited: %v", err)
	case <-ctx.Done():
		t.Fatal("first job did not start")
	}
	if serial := <-handshakes; serial != old.Leaf.SerialNumber.String() {
		t.Fatalf("first session used %s", serial)
	}

	// The first successful response is discarded. Reopening the signer state
	// models an Enrollment restart before the Executor retries.
	issued, err := request(&old, key)
	if err != nil {
		t.Fatal(err)
	}
	handler.Store(&renewalHandler{makeHandler()})
	restarted := handler.Load()
	handler.Store(&renewalHandler{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})})
	if err := manager.renew(ctx); err == nil || manager.current.Load().cert.Leaf != old.Leaf {
		t.Fatalf("failed renewal changed the active certificate: %v", err)
	}
	handler.Store(restarted)
	changed := manager.current.Load().changed
	renewCtx, stopRenewal := context.WithCancel(ctx)
	defer stopRenewal()
	go manager.Run(renewCtx)
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("automatic renewal did not install the certificate")
	}
	stopRenewal()
	if pki.issued.Load() != 1 || !bytes.Equal(manager.current.Load().cert.Leaf.Raw, issued) {
		t.Fatal("retry minted another certificate")
	}
	reloaded, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil || !bytes.Equal(reloaded.Leaf.Raw, issued) {
		t.Fatalf("restarting with the renewed certificate: %v", err)
	}

	// Queue a second job while the first still owns the original session.
	submit("job-b")
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("session failed to drain")
	}
	first, err := s.Job(ctx, "job-a")
	if err != nil || first.State != storeprotocol.Finished {
		t.Fatalf("first job: %s, %v", first.State, err)
	}
	next, err := s.Job(ctx, "job-b")
	if err != nil {
		t.Fatal(err)
	}
	// If the drain crossed the first result, the already-started claim
	// may finish on the old session. Its state must still be conclusive.
	if next.State != storeprotocol.Pending && next.State != storeprotocol.Finished {
		t.Fatalf("drain left a job in %s", next.State)
	}
	transport.CloseIdleConnections()
	secondCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { finished <- client.RunWithDrain(secondCtx, manager.current.Load().changed) }()
	select {
	case serial := <-handshakes:
		if serial != reloaded.Leaf.SerialNumber.String() {
			t.Fatalf("second session used old certificate %s", serial)
		}
	case <-ctx.Done():
		t.Fatal("second session did not connect")
	}
	for next.State != storeprotocol.Finished && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
		next, err = s.Job(ctx, "job-b")
		if err != nil {
			t.Fatal(err)
		}
	}
	if next.State != storeprotocol.Finished || executions.Load() != 2 {
		t.Fatalf("job-b=%s, total executions=%d", next.State, executions.Load())
	}
	stop()
	<-finished
	for range 2 {
		select {
		case <-sessionClosed:
		case <-ctx.Done():
			t.Fatal("Center did not detach the Executor session")
		}
	}
	registry.revoked.Store(true)
	if _, err := request(&old, key); err == nil {
		t.Fatal("revoked Executor retrieved a cached renewal")
	}
}
