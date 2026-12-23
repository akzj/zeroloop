package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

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
	r := centerpolicy.Request{User: centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node-a", Operation: "inspect"}
	if rev, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: storeprotocol.Grant{Request: r, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); rev != 1 || err != nil {
		t.Fatalf("set policy %d %v", rev, err)
	}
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
	a := storeprotocol.Grant{
		Request: centerpolicy.Request{
			User:        centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"},
			WorkspaceID: "ws-a", AgentID: "agent-a", ExecutorID: "node-a", Operation: "shell",
		},
		UserAllows: true, AgentAllows: true, ExecutorAllows: true,
	}
	b := a
	b.Request.User.ID, b.Request.WorkspaceID, b.Request.AgentID, b.Request.ExecutorID = "user-b", "ws-b", "agent-b", "node-b"
	done := make(chan error, 2)
	for _, g := range []storeprotocol.Grant{a, b} {
		go func() {
			_, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: g})
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}

	page, err := s.ExecutionPolicy(ctx, storeprotocol.ExecutionPolicyRequest{})
	if err != nil || len(page.Grants) != 2 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	for _, g := range page.Grants {
		if g.Request == a.Request {
			a = g
		} else {
			b = g
		}
	}
	if _, err := s.RevokeExecutor(ctx, "operator", "node-a"); err != nil {
		t.Fatal(err)
	}
	b.AgentAllows = false
	if rev, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyUpdate, Expected: b.Revision, Grant: b}); rev != 3 || err != nil {
		t.Fatalf("update grant = %d, %v", rev, err)
	}
	if rev, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyDelete, Expected: a.Revision, Grant: a}); rev != 4 || err != nil {
		t.Fatalf("delete grant for revoked executor = %d, %v", rev, err)
	}
	s = openTestJSON(t, path)
	b.Revision = 3
	policy, err := s.ExecutionPolicy(ctx, storeprotocol.ExecutionPolicyRequest{})
	if err != nil || policy.Revision != 4 || len(policy.Grants) != 1 || policy.Grants[0] != b {
		t.Fatalf("reopened policy = %+v, %v", policy, err)
	}
	if _, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyUpdate, Expected: a.Revision, Grant: a}); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("stale edit could restore revoked rule: %v", err)
	}
}

func TestPolicyPagesKeepTheirCursorWhenAnOlderGrantIsEdited(t *testing.T) {
	ctx := t.Context()
	s := openTestJSON(t, filepath.Join(t.TempDir(), "store.json"))
	if _, err := s.RegisterExecutor(ctx, "operator", "node", "node"); err != nil {
		t.Fatal(err)
	}
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "owner"}
	base := storeprotocol.Grant{Request: centerpolicy.Request{
		User: owner, WorkspaceID: "ws", ExecutorID: "node", Operation: "shell",
	}, UserAllows: true, AgentAllows: true, ExecutorAllows: true}
	for i := range policyPageSize + 1 {
		g := base
		g.Request.AgentID = fmt.Sprintf("agent-%02d", i)
		if _, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: g}); err != nil {
			t.Fatal(err)
		}
	}
	filter := storeprotocol.ExecutionPolicyRequest{User: &owner, WorkspaceID: "ws", ExecutorID: "node"}
	first, err := s.ExecutionPolicy(ctx, filter)
	if err != nil || len(first.Grants) != policyPageSize || first.Next == 0 {
		t.Fatalf("first page: %d, %d, %v", len(first.Grants), first.Next, err)
	}
	changed := first.Grants[0]
	changed.AgentAllows = false
	if _, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyUpdate, Expected: changed.Revision, Grant: changed}); err != nil {
		t.Fatal(err)
	}
	filter.After = first.Next
	second, err := s.ExecutionPolicy(ctx, filter)
	if err != nil || second.Next != 0 || len(second.Grants) != 1 || second.Grants[0].ID != first.Next+1 {
		t.Fatalf("second page: %+v, %v", second, err)
	}
}
