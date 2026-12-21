package centerexecutor

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerschedule"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centertask"
)

func TestCenterExecutorClientLaunchAndFinish(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	s, err := centerstore.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	certA, leafA := testClientCert(t, "node-a", 1)
	roots := x509.NewCertPool()
	roots.AddCert(leafA)
	identity, err := centeridentity.New(fixtureRegistry{s: s, pins: map[string][32]byte{"node-a": centeridentity.PublicKeyHash(leafA)}}, centeridentity.Executor, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	req := centerpolicy.Request{User: centerpolicy.Subject{Issuer: "https://issuer.fixture", ID: "user"}, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node-a", Operation: "uptime"}
	if _, err := s.ReplacePolicy(ctx, 0, []centerstore.Grant{{Request: req, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); err != nil {
		t.Fatal(err)
	}
	scheduler := centerschedule.Scheduler{CenterID: "center-a", Store: s, Authority: s}
	handler := Handler{Identity: identity, Scheduler: scheduler, ReconcileInterval: 10 * time.Millisecond}
	handlerDone := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		handler.ServeHTTP(w, r)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	defer server.Close()
	if _, err := scheduler.Submit(ctx, centerstore.JobSpec{ID: "job-1", ExecutorID: "node-a", ContentRef: "opaque", Authorization: req}); err != nil {
		t.Fatal(err)
	}
	_, workerKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	workerPub := workerKey.Public().(ed25519.PublicKey)
	h := server.Client()
	tr := h.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.Certificates = []tls.Certificate{certA}
	defer tr.CloseIdleConnections()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		errCh <- (&Client{
			HTTP:    &http.Client{Transport: tr},
			BaseURL: "wss" + strings.TrimPrefix(server.URL, "https"),
			Verify: func(p centertask.Payload, sig []byte) error {
				return centertask.Verify(workerPub, p, sig, time.Now(), nil)
			},
			Launch: func(context.Context, Offer) (centertask.Payload, []byte, error) {
				p := centertask.Payload{
					Purpose: "uptime", Version: "v1", ContentHash: centertask.HashContent([]byte("uptime")),
					ParamsHash: centertask.HashContent(nil), Permission: "uptime", TargetID: "node-a", JobID: "job-1",
					ExpiresAt: time.Now().Add(time.Minute),
				}
				sig, err := centertask.Sign(workerKey, p)
				return p, sig, err
			},
			Execute: func(context.Context, Offer, centertask.Payload) (int, string, error) {
				return 0, "logs-ref", nil
			},
		}).Run(runCtx)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		job, err := s.Job(ctx, "job-1")
		if err == nil && job.State == centerstore.Finished && job.Result.ExitCode == 0 {
			stop()
			<-errCh
			select {
			case <-handlerDone:
			case <-ctx.Done():
				t.Fatal("handler did not release the Executor session")
			}
			return
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("job not finished: %+v %v client=%v", job, err, <-errCh)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
