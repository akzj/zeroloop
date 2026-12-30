package store

import (
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestPrepareDispatchChecksCurrentPolicyAndDoesNotReissue(t *testing.T) {
	storetest.CheckDispatch(t, openContractStore)
}

func TestLeaseBoundedAndFenced(t *testing.T) {
	s, q := usageFixture(t)
	ctx := t.Context()
	if _, err := s.RegisterExecutor(ctx, "admin", "executor", "executor"); err != nil {
		t.Fatal(err)
	}
	auth := centerpolicy.Request{User: q.Owner, WorkspaceID: "ws", AgentID: "a", ExecutorID: "executor", Operation: "shell"}
	storetest.Authorize(t, s, auth)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	job := storeprotocol.JobSpec{ID: "test", ContentRef: "input", ExecutorID: "executor", Authorization: auth, TimeoutSec: 90}
	_, err := s.SubmitSealedJob(ctx, storeprotocol.SealedJobSubmission{Spec: job, Envelope: []byte("{}"), Content: centersecret.Envelope{Nonce: []byte("n"), Ciphertext: []byte("s"), WrappedKey: []byte("k")}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.Attach(ctx, "executor", "center")
	if err != nil {
		t.Fatal(err)
	}
	req := storeprotocol.DispatchRequest{Session: session, DispatchID: "d"}
	if _, err = s.PrepareDispatch(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.JobID = "test"
	if _, err = s.Acknowledge(ctx, session, "test", "d"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CancelAgentJob(ctx, storeprotocol.JobScope{User: q.Owner, WorkspaceID: "ws", AgentID: "a", ExecutorID: "executor"}, "test"); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		now = now.Add(30 * time.Second)
		if _, err = s.Heartbeat(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.Job(ctx, "test")
	if !got.CancelRequested || !got.Deadline.Equal(got.StartBy.Add(150*time.Second)) {
		t.Fatal(got)
	}
	now = got.Deadline
	if _, err = s.Heartbeat(ctx, req); err == nil {
		t.Fatal("revived expired lease")
	}
	if _, err = s.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Job(ctx, "test")
	if got.State != storeprotocol.ResultUnknown {
		t.Fatal(got)
	}
}

func TestBudgetJobAdmission(t *testing.T) {
	s, q := usageFixture(t)
	ctx := t.Context()
	if _, err := s.RegisterExecutor(ctx, "admin", "executor", "executor"); err != nil {
		t.Fatal(err)
	}
	auth := centerpolicy.Request{User: q.Owner, WorkspaceID: "ws", AgentID: "a", ExecutorID: "executor", Operation: "shell"}
	storetest.Authorize(t, s, auth)
	b := storeprotocol.BudgetQuery{Owner: q.Owner, BudgetRequest: storeprotocol.BudgetRequest{ChatRef: storeprotocol.ChatRef{WorkspaceID: "ws"}}, Set: &storeprotocol.Budget{MaxJobs: 1}}
	if _, err := s.Budget(ctx, b); err != nil {
		t.Fatal(err)
	}
	submit := func(id string) error {
		spec := storeprotocol.JobSpec{FileOperation: id == "file", ID: id, ContentRef: "input" + id, ExecutorID: "executor", WorkerID: "node", Authorization: auth}
		_, err := s.SubmitSealedJob(ctx, storeprotocol.SealedJobSubmission{Spec: spec, Envelope: []byte("{}"), Content: centersecret.Envelope{Nonce: []byte("n"), Ciphertext: []byte("s"), WrappedKey: []byte("k")}})
		return err
	}
	for range 2 {
		if err := submit("first"); err != nil {
			t.Fatal(err)
		}
	}
	if err := submit("file"); err != nil {
		t.Fatalf("file blocked by workspace limit: %v", err)
	}
	b.Set = nil
	if view, err := s.Budget(ctx, b); err != nil || view.ActiveJobs != 1 {
		t.Fatalf("command accounting: %+v %v", view, err)
	}
	if err := submit("second"); err != storeprotocol.ErrJobBudget {
		t.Fatal(err)
	}
	if _, err := s.CancelAgentJob(ctx, storeprotocol.JobScope{User: q.Owner, WorkspaceID: "ws", AgentID: "a", ExecutorID: "executor"}, "first"); err != nil {
		t.Fatal(err)
	}
	if err := submit("second"); err != nil {
		t.Fatal(err)
	}
}

func TestImmediateAdmissionAndStalePending(t *testing.T) {
	s, q := usageFixture(t)
	ctx := t.Context()
	if _, err := s.RegisterExecutor(ctx, "admin", "executor", "executor"); err != nil {
		t.Fatal(err)
	}
	auth := centerpolicy.Request{User: q.Owner, WorkspaceID: "ws", AgentID: "a", ExecutorID: "executor", Operation: "shell"}
	storetest.Authorize(t, s, auth)
	session, err := s.Attach(ctx, "executor", "center")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	prepare := func() error {
		_, err := s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "delivery", Slots: 2})
		return err
	}
	if err := prepare(); err != storeprotocol.ErrNotFound {
		t.Fatal(err)
	}
	submit := func(id string) error {
		spec := storeprotocol.JobSpec{ID: id, ExecutorID: "executor", ContentRef: "input" + id, Authorization: auth, WorkerID: "node"}
		_, err := s.SubmitSealedJob(ctx, storeprotocol.SealedJobSubmission{Immediate: true, Spec: spec, Envelope: []byte(`{"expires_at":"` + now.Add(time.Minute).Format(time.RFC3339) + `"}`), Content: centersecret.Envelope{Nonce: []byte("n"), Ciphertext: []byte("s"), WrappedKey: []byte("k")}})
		return err
	}
	for _, id := range []string{"one", "two", "one"} {
		if err := submit(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := submit("three"); err != storeprotocol.ErrExecutorBusy {
		t.Fatal(err)
	}
	if _, err := s.Job(ctx, "three"); err != storeprotocol.ErrNotFound {
		t.Fatal("busy submission was persisted", err)
	}
	now = now.Add(3 * time.Minute)
	if err := prepare(); err != storeprotocol.ErrNotFound {
		t.Fatal("offered stale job", err)
	}
	if n, err := s.Expire(ctx); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if err := submit("three"); err != nil {
		t.Fatal(err)
	}
	if err := prepare(); err != nil {
		t.Fatal(err)
	}
}
