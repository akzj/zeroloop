package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestPrepareDispatchChecksCurrentPolicyAndDoesNotReissue(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	s := openTestJSON(t, path)
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	auth := centerpolicy.Request{
		User:        centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"},
		WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node", Operation: "shell",
	}
	grant := storeprotocol.Grant{Request: auth, UserAllows: true, AgentAllows: true, ExecutorAllows: true}
	changeGrant := func(action storeprotocol.PolicyAction, expected uint64) uint64 {
		t.Helper()
		rev, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: action, Grant: grant, Expected: expected})
		if err != nil {
			t.Fatal(err)
		}
		return rev
	}
	rev := changeGrant(storeprotocol.PolicyCreate, 0)
	signed := []byte(`{"fixture":true}`)
	content := centersecret.Envelope{Nonce: []byte("nonce"), Ciphertext: []byte("sealed"), WrappedKey: []byte("key")}
	for _, id := range []string{"job", "cancelled"} {
		if _, err := s.SubmitSealedJob(ctx, storeprotocol.SealedJobSubmission{
			Spec:     storeprotocol.JobSpec{ID: id, ExecutorID: "node", ContentRef: id + "-content", Authorization: auth},
			Envelope: signed, Content: content,
		}); err != nil {
			t.Fatal(err)
		}
	}
	scope := storeprotocol.JobScope{User: auth.User, WorkspaceID: auth.WorkspaceID, AgentID: auth.AgentID, ExecutorID: auth.ExecutorID}
	if _, err := s.CancelAgentJob(ctx, scope, "cancelled"); err != nil {
		t.Fatal(err)
	}
	session, err := s.Attach(ctx, "node", "center")
	if err != nil {
		t.Fatal(err)
	}
	q := storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch"}
	changeGrant(storeprotocol.PolicyDelete, rev)
	if _, err := s.PrepareDispatch(ctx, q); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("prepared a cancelled or unauthorized job: %v", err)
	}
	changeGrant(storeprotocol.PolicyCreate, 0)
	prepared, err := s.PrepareDispatch(ctx, q)
	if err != nil || prepared.Job.Spec.ID != "job" || prepared.Job.State != storeprotocol.Claimed ||
		prepared.Job.DispatchID != q.DispatchID || !prepared.Job.StartBy.After(time.Now()) || string(prepared.Signed) != string(signed) {
		t.Fatalf("prepare: %+v, %v", prepared, err)
	}
	env, err := storeprotocol.DecodeSealed(prepared.Sealed)
	if err != nil || !env.Equal(content) {
		t.Fatalf("sealed input: %+v, %v", env, err)
	}
	s = openTestJSON(t, path)
	job, err := s.Job(ctx, "job")
	if err != nil || !job.StartBy.Equal(prepared.Job.StartBy) {
		t.Fatalf("persisted startup deadline: %+v, %v", job, err)
	}
	if _, err := s.PrepareDispatch(ctx, q); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("reissued the same job: %v", err)
	}
}
