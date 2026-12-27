package store

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestSealedSubmissionAndListJobsForUser(t *testing.T) {
	ctx := t.Context()
	s, err := OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	user := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	other := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-b"}
	auth := centerpolicy.Request{WorkspaceID: "ws1", AgentID: "agent", ExecutorID: "node-a", Operation: "shell"}
	for id, subject := range map[string]centerpolicy.Subject{"job-a": user, "job-b": other} {
		auth.User = subject
		if _, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: storeprotocol.Grant{Request: auth, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); err != nil {
			t.Fatal(err)
		}
		q := storetest.Submission(storeprotocol.JobSpec{ID: id, ExecutorID: "node-a", ContentRef: id + "-content", Authorization: auth})
		if _, err := s.SubmitSealedJob(ctx, q); err != nil {
			t.Fatal(err)
		}
		q.Envelope = nil
		if _, err := s.SubmitSealedJob(ctx, q); !errors.Is(err, storeprotocol.ErrInvalid) {
			t.Fatalf("empty envelope: %v", err)
		}
	}
	session, err := s.Attach(ctx, "node-a", "center")
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch"})
	if err != nil || !bytes.Equal(prepared.Signed, []byte(`{"fixture":true}`)) {
		t.Fatalf("prepared envelope = %q, %v", prepared.Signed, err)
	}

	jobs, err := s.ListJobsForUser(ctx, storeprotocol.JobsForUserRequest{User: user})
	if err != nil || len(jobs.Jobs) != 1 || jobs.Jobs[0].Spec.ID != "job-a" {
		t.Fatalf("list = %+v %v", jobs, err)
	}
}
