package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestDirectoryEmailAcrossLogins(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	s := openTestJSON(t, path)
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	r := centerpolicy.Request{User: owner, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node-a", Operation: "shell"}
	storetest.Authorize(t, s, r)
	for i, tc := range []struct {
		email    string
		verified bool
		want     string
	}{
		{"first@example.org", true, "first@example.org"},
		{"new@example.org", true, "new@example.org"},
		{"other@example.org", false, ""},
	} {
		sessions := &centeroidc.MemorySessions{RecordEmail: s.RecordEmail}
		if err := sessions.Replace(ctx, [32]byte{}, [32]byte{byte(i + 1)}, centeroidc.Session{Subject: owner, Email: tc.email, EmailVerified: tc.verified, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		s = openTestJSON(t, path)
		dir, err := s.AccessDirectory(ctx, storeprotocol.LookupRequest{})
		if err != nil || len(dir.Items) != 1 || dir.Items[0].OwnerEmail != tc.want {
			t.Fatalf("directory: %+v %v", dir, err)
		}
		policy, err := s.ExecutionPolicy(ctx, storeprotocol.ExecutionPolicyRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if len(policy.UserEmails) != 0 {
				t.Fatal("stale email")
			}
		} else if len(policy.UserEmails) != 1 || policy.UserEmails[0].User != owner || policy.UserEmails[0].Email != tc.want {
			t.Fatalf("policy: %+v", policy)
		}
		if rev, err := centerpolicy.Check(ctx, s, r); err != nil || rev != 1 {
			t.Fatalf("authorization changed: %d %v", rev, err)
		}
	}
}
