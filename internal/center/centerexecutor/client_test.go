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

	"github.com/akzj/zeroloop/internal/centerprotocol"

	executorclient "github.com/akzj/zeroloop/internal/executor/centerexecutor"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centertask"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestCenterExecutorClientLaunchAndFinish(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	s, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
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
	req := centerpolicy.Request{User: centerpolicy.Subject{Issuer: "https://issuer.fixture", ID: "user"}, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node-a", Operation: "shell"}
	storetest.Authorize(t, s, req)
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
	workers := map[string]string{"job-0": "untrusted-worker", "job-1": "worker-a", "job-2": "worker-b"}
	trusted := make(map[string]ed25519.PublicKey)
	for jobID, workerID := range workers {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		ref := "content-" + jobID
		q := storetest.Submission(storeprotocol.JobSpec{ID: jobID, ExecutorID: "node-a", ContentRef: ref, Authorization: req})
		payload := centertask.Payload{
			WorkerID: workerID, Purpose: ref, Permission: ref, Version: centertask.VersionShellV1,
			TargetID: "node-a", JobID: jobID, ExpiresAt: time.Now().Add(time.Minute),
			ContentHash: centertask.HashContent(q.Content.SignedBytes()),
		}
		sig, err := centertask.Sign(key, payload)
		if err != nil {
			t.Fatal(err)
		}
		q.Envelope, err = centertask.MarshalEnvelope(centertask.NewEnvelope(payload, sig))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SubmitSealedJob(ctx, q); err != nil {
			t.Fatal(err)
		}
		if jobID != "job-0" {
			trusted[workerID] = pub
		}
	}
	h := server.Client()
	tr := h.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.Certificates = []tls.Certificate{certA}
	defer tr.CloseIdleConnections()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		errCh <- (&executorclient.Client{
			Dial: executorclient.WebSocketDialer(&http.Client{Transport: tr}, "wss"+strings.TrimPrefix(server.URL, "https")),
			Verify: func(p centertask.Payload, sig []byte) error {
				return centertask.Verify(trusted[p.WorkerID], p, sig, time.Now(), nil)
			},
			Execute: func(_ context.Context, offer executorclient.Offer, p centertask.Payload) (centerprotocol.Result, error) {
				if offer.JobID == "job-0" || p.WorkerID != workers[offer.JobID] {
					t.Error("unexpected job execution")
				}
				return centerprotocol.Result{Trace: centerprotocol.ExecutorTrace{Execute: time.Millisecond}, ExitCode: 0, LogsRef: "logs-ref"}, nil
			},
		}).Run(runCtx)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		job, err := s.Job(ctx, "job-2")
		if err == nil && job.State == storeprotocol.Finished && job.Result.ExitCode == 0 {
			if job.Trace.Executor.Execute != time.Millisecond || job.Trace.Executor.Dispatch <= 0 || job.Trace.Executor.Return <= 0 || job.Trace.Ack <= 0 || job.Trace.Finish < job.Trace.Ack {
				t.Fatalf("missing trace: %+v", job.Trace)
			}
			// A persisted receipt replayed by a reconnecting Executor has no trace.
			replay, err := s.Finish(ctx, job.IssuedTo, job.Spec.ID, job.DispatchID, storeprotocol.Result{LogsRef: "logs-ref"})
			if err != nil || replay.Trace != job.Trace {
				t.Fatalf("trace changed result replay: %+v %v", replay, err)
			}
			for id, code := range map[string]int{"job-0": 125, "job-1": 0} {
				result, err := s.Job(ctx, id)
				if err != nil || result.State != storeprotocol.Finished || result.Result.ExitCode != code {
					t.Fatalf("%s: %+v %v", id, result, err)
				}
			}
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
