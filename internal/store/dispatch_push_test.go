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
