package center

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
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

	"github.com/akzj/zeroloop/internal/store/storetest"

	"github.com/akzj/zeroloop/internal/center/centerexecutor"
	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	executorclient "github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/keyservice"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent"
	"github.com/akzj/zeroloop/protocol"
)

func TestJobsSubmitSignedAndDeliverCompletionEvent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	storePath := filepath.Join(t.TempDir(), "store.json")
	s, err := storeimpl.OpenJSON(storePath)
	if err != nil {
		t.Fatal(err)
	}
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	if _, err := s.CreateWorkspace(ctx, owner, "ws1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAgent(ctx, owner, "ws1", "agent", "bot"); err != nil {
		t.Fatal(err)
	}
	workerCert, workerLeaf := testNodeCert(t, "worker", "worker-a")
	execCert, execLeaf := testNodeCert(t, "executor", "node-a")
	if _, err := s.RegisterWorker(ctx, "worker-a", centeridentity.PublicKeyHash(workerLeaf)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	req := centerpolicy.Request{
		User: owner, WorkspaceID: "ws1", AgentID: "agent", ExecutorID: "node-a", Operation: "shell",
	}
	storetest.Authorize(t, s, req)

	workerRoots := x509.NewCertPool()
	workerRoots.AddCert(workerLeaf)
	execRoots := x509.NewCertPool()
	execRoots.AddCert(execLeaf)
	workerAuth, err := centeridentity.New(s, centeridentity.Worker, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	execAuth, err := centeridentity.New(jobsExecPins{s: s, pins: map[string][32]byte{"node-a": centeridentity.PublicKeyHash(execLeaf)}}, centeridentity.Executor, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	sched := centerschedule.Scheduler{CenterID: "center-a", Store: s, Authority: s}

	workerMux := http.NewServeMux()
	seedJobOrigin(ctx, t, s, owner)
	workerMux.Handle("POST /v1/jobs", jobSubmitHandler(workerAuth, sched, s, s, s.ResolveAgentScope))
	workerSrv := httptest.NewUnstartedServer(workerMux)
	workerSrv.Config.ErrorLog = log.New(io.Discard, "", 0)
	workerSrv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: workerRoots}
	workerSrv.StartTLS()
	defer workerSrv.Close()

	ready := make(chan struct{})
	wake := make(chan struct{}, 1)
	execMux := newRouter()
	execMux.GET(centerprotocol.ExecutorPath, serveHTTP(centerexecutor.Handler{Subscribe: func(string) (<-chan struct{}, func()) { close(ready); return wake, func() {} }, Identity: execAuth, Scheduler: sched, ReconcileInterval: 10 * time.Millisecond}))
	execSrv := httptest.NewUnstartedServer(execMux)
	execSrv.Config.ErrorLog = log.New(io.Discard, "", 0)
	execSrv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: execRoots}
	execSrv.StartTLS()
	defer execSrv.Close()

	_, signKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signPub := signKey.Public().(ed25519.PublicKey)
	if err := s.BindWorkerSignKey(ctx, "worker-a", signPub); err != nil {
		t.Fatal(err)
	}
	dataKey := make([]byte, 32)
	rand.Read(dataKey)

	wTr := workerSrv.Client().Transport.(*http.Transport).Clone()
	wTr.TLSClientConfig.Certificates = []tls.Certificate{workerCert}
	defer wTr.CloseIdleConnections()
	jobs := &workeragent.JobClient{
		WorkerID: "worker-a", HTTP: &http.Client{Transport: wTr}, BaseURL: workerSrv.URL, SignKey: signKey,
		KeyService: jobFixture{key: dataKey},
	}
	ref := protocol.AgentRef{WorkspaceID: "ws1", AgentID: "agent"}
	jobs.WorkerID = "worker-b"
	if _, err := jobs.SubmitShell(ctx, ref, "node-a", "uptime", "event-1", "wrong-worker"); err == nil {
		t.Fatal("accepted a signed Worker ID that differs from the mTLS identity")
	}
	jobs.WorkerID = "worker-a"
	_, wrongKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jobs.SignKey = wrongKey
	if _, err := jobs.SubmitShell(ctx, ref, "node-a", "uptime", "event-1", "wrong-key"); err == nil {
		t.Fatal("accepted a Worker signature made with a different key")
	}
	jobs.SignKey = signKey
	if _, err := jobs.SubmitShell(ctx, ref, "node-a", "uptime", "event-1", "offline"); err == nil {
		t.Fatal("accepted offline job")
	}
	eTr := execSrv.Client().Transport.(*http.Transport).Clone()
	eTr.TLSClientConfig.Certificates = []tls.Certificate{execCert}
	defer eTr.CloseIdleConnections()
	httpClient := &http.Client{Transport: eTr}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	errCh := make(chan error, 1)
	longStarted := make(chan struct{})
	rotate := make(chan struct{})
	const capacity = 8
	held := make(chan struct{}, capacity)
	release := make(chan struct{})
	receipts := make(chan string, capacity)
	go func() {
		errCh <- (&executorclient.Client{
			Acknowledge: func(o executorclient.Offer) error { receipts <- o.JobID; return nil },
			Dial:        executorclient.WebSocketDialer(httpClient, "wss"+execSrv.URL[len("https"):]),
			Verify: func(p centertask.Payload, sig []byte) error {
				return centertask.Verify(signPub, p, sig, time.Now(), nil)
			},
			Execute: func(ctx context.Context, offer executorclient.Offer, p centertask.Payload) (centerprotocol.Result, error) {
				task, err := openSealedCommand(offer, p, dataKey)
				if err != nil {
					return centerprotocol.Result{}, err
				}
				if p.ParamsHash == centertask.FileParamsHash() {
					tool, _, err := centerprotocol.DecodeFileJob(task)
					if err != nil || tool != p.JobID {
						return centerprotocol.Result{}, errors.New("invalid file request")
					}
					return centerprotocol.Result{ExitCode: 0}, nil
				}
				if task == "hold" {
					held <- struct{}{}
					select {
					case <-offer.Cancelled:
						return centerprotocol.Result{Cancelled: true, ExitCode: 130}, nil
					case <-release:
						return centerprotocol.Result{ExitCode: 0}, nil
					case <-ctx.Done():
						return centerprotocol.Result{}, ctx.Err()
					}
				}
				if task == "long" {
					close(longStarted)
					select {
					case <-offer.Cancelled:
						return centerprotocol.Result{Cancelled: true, ExitCode: 130}, nil
					case <-ctx.Done():
						return centerprotocol.Result{}, ctx.Err()
					}
				}
				if task != "uptime" {
					return centerprotocol.Result{}, errors.New("unexpected task input")
				}
				return centerprotocol.Result{ExitCode: 0, LogsRef: "local-logs"}, nil
			},
		}).RunWithDrain(runCtx, rotate)
	}()

	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	jobID, err := jobs.SubmitShell(ctx, ref, "node-a", "uptime", "event-1", "job-1")
	if err != nil || jobID == "" {
		t.Fatalf("submit: %q %v", jobID, err)
	}
	jobMeta, err := s.Job(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if jobMeta.Spec.ContentRef == "uptime" {
		t.Fatal("content_ref must be opaque, not the command")
	}
	sealedEnv, err := s.GetSealed(ctx, jobMeta.Spec.ContentRef)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := centersecret.Decrypt(dataKey, sealedEnv)
	if err != nil || string(plain) != "uptime" {
		t.Fatalf("open sealed content: %q %v", plain, err)
	}
	rawDisk, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDisk), `"content_ref":"uptime"`) || strings.Contains(string(rawDisk), `"purpose":"uptime"`) {
		t.Fatal("plaintext command present as content_ref/purpose in store.json")
	}

	wake <- struct{}{}
	deadline := time.Now().Add(4 * time.Second)
	for {
		job, err := s.Job(ctx, jobID)
		if err == nil && job.State == storeprotocol.Finished && job.Result.ExitCode == 0 {
			break
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("job not finished: %+v %v client=%v", job, err, <-errCh)
		}
		time.Sleep(20 * time.Millisecond)
	}
	awaitReceipt := func(want string) {
		t.Helper()
		select {
		case id := <-receipts:
			if id != want {
				t.Fatalf("ack %s, want %s", id, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	awaitReceipt(jobID)

	after, err := s.ListMessages(ctx, owner, "ws1", "agent", 100)
	if err != nil || len(after) != 1 || after[0].ID != "event-1" {
		t.Fatalf("job result entered transcript: %+v %v", after, err)
	}
	request := storeprotocol.InboxRequest{WorkerID: "worker-a"}
	next, err := s.NextInbox(ctx, request)
	if err != nil || len(next) != 1 || next[0].WorkspaceSeq != 2 || next[0].AgentSeq != 2 ||
		next[0].Event.ID != "job:"+jobID || next[0].Event.OriginID != "event-1" || !strings.Contains(string(next[0].Event.Payload), `"type":"job_finished"`) {
		t.Fatalf("missing completion event: %+v %v", next, err)
	}
	receipt := storeprotocol.InboxReceipt{WorkspaceID: next[0].WorkspaceID, WorkerID: "worker-a", Through: next[0].WorkspaceSeq}
	if _, err := s.AcknowledgeInbox(ctx, receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcknowledgeInbox(ctx, receipt); err != nil {
		t.Fatal("receipt replay", err)
	}
	next, err = s.NextInbox(ctx, request)
	if !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("duplicate job event: %+v %v", next, err)
	}

	// A silent, long-running job must not hold the WSS channel hostage.
	submit := func(id, command string) {
		t.Helper()
		if _, err := jobs.SubmitShell(ctx, ref, "node-a", command, "event-1", id); err != nil {
			t.Fatal(err)
		}
		wake <- struct{}{}
	}
	submit("long", "long")
	select {
	case <-longStarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	submit("short", "uptime")
	awaitReceipt("short")
	scope := storeprotocol.JobScope{User: owner, WorkspaceID: "ws1", AgentID: "agent", ExecutorID: "node-a"}
	if _, err := s.CancelAgentJob(ctx, scope, "long"); err != nil {
		t.Fatal(err)
	}
	awaitReceipt("long")
	if job, err := s.Job(ctx, "long"); err != nil || !job.Result.Cancelled {
		t.Fatalf("long job: %+v %v", job, err)
	}
	remaining := make(map[string]bool, capacity)
	for i := range capacity {
		id := fmt.Sprintf("held-%d", i)
		remaining[id] = true
		submit(id, "hold")
		select {
		case <-held:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if _, err := jobs.SubmitShell(ctx, ref, "node-a", "uptime", "event-1", "overflow"); !errors.Is(err, workeragent.ErrExecutorBusy) {
		t.Fatalf("full executor: %v", err)
	}
	if _, err := s.Job(ctx, "overflow"); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatal("queued overflow", err)
	}
	// Read and edit must both finish before releasing any of the eight commands.
	replacement := "after"
	files := map[string]centerprotocol.FileRequest{
		centerprotocol.ToolReadFile: {Ranges: []centerprotocol.FileRange{{Path: "example", Start: 1, End: 1}}},
		centerprotocol.ToolEditFile: {Path: "example", Version: strings.Repeat("a", 64), Edits: []centerprotocol.FileEdit{{Old: "before", New: &replacement}}},
	}
	for tool, req := range files {
		script, err := centerprotocol.EncodeFileJob(tool, req)
		if err != nil {
			t.Fatal(err)
		}
		submit(tool, script)
		awaitReceipt(tool)
		if job, err := s.Job(ctx, tool); err != nil || !job.Spec.FileOperation || job.State != storeprotocol.Finished || job.Result.ExitCode != 0 {
			t.Fatalf("file while full: %+v %v", job, err)
		}
	}
	// Control requests must still work when all eight execution slots are held.
	page, err := s.JobsForAgent(ctx, storeprotocol.AgentJobsRequest{Scope: scope})
	if err != nil || len(page.Jobs) < capacity {
		t.Fatalf("list while full: %d jobs, %v", len(page.Jobs), err)
	}
	const target = "held-3"
	if read, err := s.ReadAgentJob(ctx, storeprotocol.JobReadRequest{Scope: scope, ID: target}); err != nil || read.Job.Spec.ID != target {
		t.Fatalf("read while full: %v", err)
	}
	if _, err := s.CancelAgentJob(ctx, scope, target); err != nil {
		t.Fatal(err)
	}
	awaitReceipt(target)
	if job, err := s.Job(ctx, target); err != nil || !job.Result.Cancelled {
		t.Fatalf("cancel while full: %+v %v", job, err)
	}
	delete(remaining, target)
	submit("replacement", "hold")
	remaining["replacement"] = true
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(rotate)
	close(release)
	if err := <-errCh; err != nil {
		t.Fatal("rotation", err)
	}
	for range capacity {
		select {
		case id := <-receipts:
			if !remaining[id] {
				t.Fatal("unexpected receipt", id)
			}
			delete(remaining, id)
		default:
			t.Fatalf("rotation lost receipts %v", remaining)
		}
	}
}

func TestJobsPolicyDeniesUnauthorizedSubmission(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	s, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	workerCert, workerLeaf := testNodeCert(t, "worker", "worker-a")
	if _, err := s.RegisterWorker(ctx, "worker-a", centeridentity.PublicKeyHash(workerLeaf)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	// No policy grant — submit must conflict.
	workerRoots := x509.NewCertPool()
	workerRoots.AddCert(workerLeaf)
	workerAuth, err := centeridentity.New(s, centeridentity.Worker, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	sched := centerschedule.Scheduler{CenterID: "center-a", Store: s, Authority: s}

	workerMux := http.NewServeMux()
	seedJobOrigin(ctx, t, s, owner)
	workerMux.Handle("POST /v1/jobs", jobSubmitHandler(workerAuth, sched, s, s, s.ResolveAgentScope))
	workerSrv := httptest.NewUnstartedServer(workerMux)
	workerSrv.Config.ErrorLog = log.New(io.Discard, "", 0)
	workerSrv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: workerRoots}
	workerSrv.StartTLS()
	defer workerSrv.Close()

	_, signKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.BindWorkerSignKey(ctx, "worker-a", signKey.Public().(ed25519.PublicKey)); err != nil {
		t.Fatal(err)
	}
	dataKey := make([]byte, 32)
	rand.Read(dataKey)
	wTr := workerSrv.Client().Transport.(*http.Transport).Clone()
	wTr.TLSClientConfig.Certificates = []tls.Certificate{workerCert}
	defer wTr.CloseIdleConnections()
	jobs := &workeragent.JobClient{
		WorkerID: "worker-a", HTTP: &http.Client{Transport: wTr}, BaseURL: workerSrv.URL, SignKey: signKey,
		KeyService: jobFixture{key: dataKey},
	}
	if _, err := jobs.SubmitShell(ctx, protocol.AgentRef{WorkspaceID: "ws1", AgentID: "agent"}, "node-a", "uptime", "event-1", "job-1"); err == nil {
		t.Fatal("policy deny expected")
	}

}

func TestJobsRejectTamperedEnvelope(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	s, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	workerCert, workerLeaf := testNodeCert(t, "worker", "worker-a")
	if _, err := s.RegisterWorker(ctx, "worker-a", centeridentity.PublicKeyHash(workerLeaf)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	req := centerpolicy.Request{
		User: owner, WorkspaceID: "ws1", AgentID: "agent", ExecutorID: "node-a", Operation: "shell",
	}
	storetest.Authorize(t, s, req)
	workerRoots := x509.NewCertPool()
	workerRoots.AddCert(workerLeaf)
	workerAuth, err := centeridentity.New(s, centeridentity.Worker, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	sched := centerschedule.Scheduler{CenterID: "center-a", Store: s, Authority: s}
	mux := http.NewServeMux()
	seedJobOrigin(ctx, t, s, owner)
	mux.Handle("POST /v1/jobs", jobSubmitHandler(workerAuth, sched, s, s, s.ResolveAgentScope))
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: workerRoots}
	srv.StartTLS()
	defer srv.Close()

	_, signKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dataKey := make([]byte, 32)
	rand.Read(dataKey)
	sealed, err := (jobFixture{key: dataKey}).SealInput(ctx, keyservice.Job{}, "", []byte("uptime"))
	if err != nil {
		t.Fatal(err)
	}
	payload := centertask.Payload{
		WorkerID: "worker-a", Purpose: "content-tamper", Version: centertask.VersionShellV1, ContentHash: centertask.HashContent(sealed.Ciphertext),
		Permission: "content-tamper", TargetID: "node-a", JobID: "job-tamper",
		ExpiresAt: time.Now().Add(time.Minute).UTC().Truncate(time.Second),
	}
	sig, err := centertask.Sign(signKey, payload)
	if err != nil {
		t.Fatal(err)
	}
	env := centertask.NewEnvelope(payload, sig)
	env.Purpose = "evil" // mismatch vs ContentRef / hash checks
	body, _ := json.Marshal(map[string]any{
		"id": "job-tamper", "executor_id": "node-a", "content_ref": "content-tamper",
		"authorization": req, "envelope": env, "sealed": sealed,
	})
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.Certificates = []tls.Certificate{workerCert}
	defer tr.CloseIdleConnections()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/jobs", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	httpReq.Header.Set("X-Zeroloop-Source-Event", "event-1")
	res, err := (&http.Client{Transport: tr}).Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("tampered submit: %d", res.StatusCode)
	}

	replay := centertask.NewMemoryReplay()
	good := payload
	if err := centertask.Verify(signKey.Public().(ed25519.PublicKey), good, sig, time.Now(), replay); err != nil {
		t.Fatal(err)
	}
	if err := centertask.Verify(signKey.Public().(ed25519.PublicKey), good, sig, time.Now(), replay); err != centertask.ErrReplay {
		t.Fatalf("replay: %v", err)
	}
}

func openSealedCommand(offer executorclient.Offer, p centertask.Payload, dataKey []byte) (string, error) {
	env, err := storeprotocol.DecodeSealed(offer.Sealed)
	if err != nil {
		return "", err
	}
	if p.ContentHash != centertask.HashContent(env.SignedBytes()) {
		return "", centertask.ErrInvalid
	}
	plain, err := centersecret.Decrypt(dataKey, env)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

type jobsExecPins struct {
	s    *storeimpl.JSON
	pins map[string][32]byte
}

func (r jobsExecPins) Binding(ctx context.Context, n centeridentity.Node) (centeridentity.Binding, error) {
	row, err := r.s.LookupExecutor(ctx, n.ID)
	return centeridentity.Binding{Node: n, PublicKeyHash: r.pins[n.ID], Enabled: row.State == storeprotocol.Active}, err
}

func testNodeCert(t *testing.T, role, id string) (tls.Certificate, *x509.Certificate) {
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

func seedJobOrigin(ctx context.Context, t *testing.T, s *storeimpl.JSON, owner centerpolicy.Subject) {
	t.Helper()
	if _, err := s.CreateWorkspace(ctx, owner, "ws1"); err != nil && !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.CreateAgent(ctx, owner, "ws1", "agent", "agent"); err != nil && !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.AppendMessage(ctx, owner, storeprotocol.ChatMessage{ID: "event-1", WorkspaceID: "ws1", AgentID: "agent", Kind: storeprotocol.ChatUser, Images: testChatRef(storeprotocol.ChatUser)}); err != nil {
		t.Fatal(err)
	}
	batch, err := s.NextInbox(ctx, storeprotocol.InboxRequest{WorkerID: "worker-a"})
	if err != nil || len(batch) != 1 {
		t.Fatalf("seed origin delivery: %+v %v", batch, err)
	}
	if _, err := s.AcknowledgeInbox(ctx, storeprotocol.InboxReceipt{WorkspaceID: "ws1", WorkerID: "worker-a", Through: batch[0].WorkspaceSeq}); err != nil {
		t.Fatal(err)
	}
}

type jobFixture struct {
	workeragent.JobKeyService
	key []byte
}

func (f jobFixture) SealInput(_ context.Context, _ keyservice.Job, _ string, plaintext []byte) (centersecret.Envelope, error) {
	env, err := centersecret.Encrypt(f.key, plaintext)
	env.WrappedKey = []byte("vault:v1:fixture")
	return env, err
}
