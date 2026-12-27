package store

import (
	"errors"
	"fmt"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestPolicyAuthorizationAfterReopenAndRevocation(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "policy.json")
	s := openTestJSON(t, path)
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	r := centerpolicy.Request{User: centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node-a", Operation: "shell"}
	storetest.Authorize(t, s, r)
	s = openTestJSON(t, path)
	if rev, err := centerpolicy.Check(ctx, s, r); rev != 1 || err != nil {
		t.Fatalf("synced policy %d %v", rev, err)
	}
	if _, err := s.RevokeExecutor(ctx, "operator", "node-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := centerpolicy.Check(ctx, s, r); !errors.Is(err, centerpolicy.ErrDenied) {
		t.Fatalf("revoked target = %v", err)
	}
}

func TestPolicyChangesOnlyEditTheSelectedRule(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	s := openTestJSON(t, path)
	for _, executor := range []string{"node-a", "node-b"} {
		if _, err := s.RegisterExecutor(ctx, "operator", executor, executor); err != nil {
			t.Fatal(err)
		}
	}
	a := storeprotocol.ExecutorDelegation{User: centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}, ExecutorID: "node-a", Operation: "shell"}
	b := a
	b.User.ID = "user-b"
	b.ExecutorID = "node-b"
	done := make(chan error, 2)
	for _, d := range []storeprotocol.ExecutorDelegation{a, b} {
		go func() {
			_, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyCreate, Delegation: d})
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.ExecutionPolicy(ctx, storeprotocol.ExecutionPolicyRequest{})
	if err != nil || len(page.Delegations) != 2 {
		t.Fatalf("page %+v %v", page, err)
	}
	for _, d := range page.Delegations {
		if d.User == a.User {
			a = d
		} else {
			b = d
		}
	}
	if _, err := s.RevokeExecutor(ctx, "operator", "node-a"); err != nil {
		t.Fatal(err)
	}
	del := storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyDelete, Expected: a.Revision, Delegation: a}
	if rev, err := s.ChangePolicyDelegation(ctx, del); rev != 3 || err != nil {
		t.Fatalf("delete %d %v", rev, err)
	}
	s = openTestJSON(t, path)
	page, err = s.ExecutionPolicy(ctx, storeprotocol.ExecutionPolicyRequest{})
	if err != nil || len(page.Delegations) != 1 || page.Delegations[0] != b {
		t.Fatalf("reopen %+v %v", page, err)
	}
	if _, err := s.ChangePolicyDelegation(ctx, del); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("stale delete: %v", err)
	}
}

func TestPolicyPagesKeepCursorAfterDeletion(t *testing.T) {
	ctx := t.Context()
	s := openTestJSON(t, filepath.Join(t.TempDir(), "store.json"))
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	for i := range policyPageSize + 1 {
		d := storeprotocol.ExecutorDelegation{User: centerpolicy.Subject{Issuer: "https://idp.fixture", ID: fmt.Sprintf("user-%d", i)}, ExecutorID: "node", Operation: "shell"}
		if _, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyCreate, Delegation: d}); err != nil {
			t.Fatal(err)
		}
	}
	filter := storeprotocol.ExecutionPolicyRequest{ExecutorID: "node"}
	first, err := s.ExecutionPolicy(ctx, filter)
	if err != nil || len(first.Delegations) != policyPageSize || first.Next == 0 {
		t.Fatal("first page", err)
	}
	d := first.Delegations[0]
	if _, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyDelete, Delegation: d, Expected: d.Revision}); err != nil {
		t.Fatal(err)
	}
	filter.After = first.Next
	last, err := s.ExecutionPolicy(ctx, filter)
	if err != nil || last.Next != 0 || len(last.Delegations) != 1 || last.Delegations[0].ID != first.Next+1 {
		t.Fatalf("last page %+v %v", last, err)
	}
}

func TestUserTrustChainAcrossWorkspaces(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db.json")
	s := openTestJSON(t, path)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	owner := centerpolicy.Subject{Issuer: "https://issuer.fixture", ID: "u"}
	other := owner
	other.Issuer = "https://other.fixture"
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	d := storeprotocol.ExecutorDelegation{User: owner, ExecutorID: "node", Operation: "shell", ExpiresAt: now.Add(10 * time.Minute)}
	create := storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyCreate, Delegation: d}
	rev, err := s.ChangePolicyDelegation(ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	q := storeprotocol.AgentExecutorAccessUpdate{AgentExecutorAccessRequest: storeprotocol.AgentExecutorAccessRequest{Owner: owner, ChatRef: storeprotocol.ChatRef{AgentID: "bot"}}, ExecutorID: "node", Operation: "shell", Expected: rev, Enabled: true, DurationMinutes: 30}
	for _, ws := range []string{"one", "two"} {
		q.WorkspaceID = ws
		if _, err := s.CreateWorkspace(ctx, owner, ws); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateAgent(ctx, owner, ws, "bot", "bot"); err != nil {
			t.Fatal(err)
		}
		if s.agentGrants(owner, ws, "bot")[executorOperation{"node", "shell"}].allows() {
			t.Fatal("implicit opt-in")
		}
		access, err := s.SetAgentExecutorAccess(ctx, q)
		if err != nil || !access.ExpiresAt.Equal(d.ExpiresAt) {
			t.Fatalf("lease %+v %v", access, err)
		}
		if len(s.agentGrants(other, ws, "bot")) != 0 {
			t.Fatal("cross issuer")
		}
	}
	foreign := q
	foreign.Owner = other
	if _, err := s.SetAgentExecutorAccess(ctx, foreign); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatal("foreign access", err)
	}
	s = openTestJSON(t, path)
	s.now = func() time.Time { return now }
	auth := centerpolicy.Request{User: owner, WorkspaceID: "one", AgentID: "bot", ExecutorID: "node", Operation: "shell"}
	if _, err := s.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{Authorization: auth, ID: "job", ExecutorID: "node", ContentRef: "content"})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyDelete, Delegation: d, Expected: rev}); err != nil {
		t.Fatal(err)
	}
	if s.state.Jobs["job"].State != storeprotocol.Cancelled {
		t.Fatal("queued job not cancelled")
	}
	newRev, err := s.ChangePolicyDelegation(ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	for _, ws := range []string{"one", "two"} {
		if s.agentGrants(owner, ws, "bot")[executorOperation{"node", "shell"}].allows() {
			t.Fatal("resurrected opt-in")
		}
	}
	if _, err := s.SetAgentExecutorAccess(ctx, q); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatal("stale grant", err)
	}
	q.Expected = newRev
	q.DurationMinutes = 0
	if a, err := s.SetAgentExecutorAccess(ctx, q); err != nil || !a.ExpiresAt.Equal(d.ExpiresAt) {
		t.Fatal("permanent exceeded parent", err)
	}
	now = d.ExpiresAt
	if len(s.agentGrants(owner, "two", "bot")) != 0 {
		t.Fatal("expired user grant")
	}
	if _, err := s.SetAgentExecutorAccess(ctx, q); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatal("expired opt-in", err)
	}
}
