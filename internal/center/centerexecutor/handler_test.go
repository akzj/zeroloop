package centerexecutor

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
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

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/coder/websocket"
)

type fixtureRegistry struct {
	s    *storeimpl.JSON
	pins map[string][32]byte
}

func (r fixtureRegistry) Binding(ctx context.Context, n centeridentity.Node) (centeridentity.Binding, error) {
	row, err := r.s.LookupExecutor(ctx, n.ID)
	return centeridentity.Binding{Node: n, PublicKeyHash: r.pins[n.ID], Enabled: row.State == storeprotocol.Active}, err
}

func TestExecutorWSSAdmitsOnlyRepliesAndDisconnectsAfterRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"node-a", "node-b"} {
		if _, err := s.RegisterExecutor(ctx, "operator", id, id); err != nil {
			t.Fatal(err)
		}
	}
	certA, leafA := testClientCert(t, "node-a", 1)
	certB, leafB := testClientCert(t, "node-b", 2)
	roots := x509.NewCertPool()
	roots.AddCert(leafA)
	roots.AddCert(leafB)
	a, err := centeridentity.New(fixtureRegistry{s: s, pins: map[string][32]byte{"node-a": centeridentity.PublicKeyHash(leafA), "node-b": centeridentity.PublicKeyHash(leafB)}}, centeridentity.Executor, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	scheduler := centerschedule.Scheduler{CenterID: "center-a", Store: s}
	wake := make(chan struct{}, 1)
	handler := Handler{Subscribe: func(string) (<-chan struct{}, func()) { return wake, func() {} }, Identity: a, Scheduler: scheduler, ReconcileInterval: 10 * time.Millisecond}
	stopped := make(chan struct{}, 2)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { stopped <- struct{}{} }()
		handler.ServeHTTP(w, r)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	defer server.Close()
	connect := func(cert tls.Certificate, protocol string) *websocket.Conn {
		t.Helper()
		h := server.Client()
		tr := h.Transport.(*http.Transport).Clone()
		tr.TLSClientConfig.Certificates = []tls.Certificate{cert}
		t.Cleanup(tr.CloseIdleConnections)
		c, _, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(server.URL, "https")+centerprotocol.ExecutorPath, &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr}, Subprotocols: []string{protocol}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.CloseNow() })
		return c
	}
	write := func(c *websocket.Conn, msg string) {
		t.Helper()
		if err := c.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	read := func(c *websocket.Conn) centerprotocol.ExecutorFrame {
		t.Helper()
		_, body, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var f centerprotocol.ExecutorFrame
		if err := json.Unmarshal(body, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	aConn := connect(certA, centerprotocol.ExecutorDrainSubprotocol)
	write(aConn, `{"type":"ready"}`)
	auth := storetest.Grant(t, s, "node-a")
	if _, err := s.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: "job-a", ExecutorID: "node-a", ContentRef: "opaque-a", Authorization: auth})); err != nil {
		t.Fatal(err)
	}
	wake <- struct{}{}
	offer := read(aConn)
	if offer.Type != "offer" || offer.JobID != "job-a" || offer.ContentRef != "opaque-a" {
		t.Fatalf("offer: %+v", offer)
	}
	write(aConn, `{"type":"received","job_id":"job-a","dispatch_id":"`+offer.DispatchID+`"}`)
	if _, err := s.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: "queued-job", ExecutorID: "node-a", ContentRef: "opaque-queued", Authorization: auth})); err != nil {
		t.Fatal(err)
	}
	write(aConn, `{"type":"drain"}`)
	write(aConn, `{"type":"result","job_id":"job-a","dispatch_id":"`+offer.DispatchID+`","result":{"exit_code":7}}`)
	if ack := read(aConn); ack.Type != "result_ack" || ack.State != storeprotocol.Finished {
		t.Fatalf("result: %+v", ack)
	}
	if ack := read(aConn); ack.Type != "drain_ack" {
		t.Fatalf("drain acknowledgment: %+v", ack)
	}
	if queued, err := s.Job(ctx, "queued-job"); err != nil || queued.State != storeprotocol.Pending {
		t.Fatalf("draining session claimed another job: %+v, %v", queued, err)
	}
	bConn := connect(certB, centerprotocol.ExecutorSubprotocol)
	write(bConn, `{"type":"send_to","job_id":"job-a","dispatch_id":"`+offer.DispatchID+`"}`)
	if _, _, err := bConn.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("unexpected reply from prohibited type: %v", err)
	}
	if job, err := s.Job(ctx, "job-a"); err != nil || job.State != storeprotocol.Finished || job.Result.ExitCode != 7 {
		t.Fatalf("other node changed job: %+v %v", job, err)
	}
	if _, err := s.RevokeExecutor(ctx, "operator", "node-a"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := aConn.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("revoked connection did not close: %v", err)
	}
	for range 2 {
		select {
		case <-stopped:
		case <-ctx.Done():
			t.Fatal("Executor handler did not finish")
		}
	}
}

func testClientCert(t *testing.T, id string, n int64) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse("spiffe://edge.fixture/executor/" + id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	templ := &x509.Certificate{SerialNumber: big.NewInt(n), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute), URIs: []*url.URL{u}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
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
