package store

import (
	"errors"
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
	if rev, err := s.ReplacePolicy(ctx, 0, []storeprotocol.Grant{{Request: r, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); rev != 1 || err != nil {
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
