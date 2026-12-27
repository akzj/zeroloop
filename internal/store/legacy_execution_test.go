package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestRetireRegisteredTasks(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "old.json")
	s := openTestJSON(t, path)
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "owner"}
	old := centerpolicy.Request{User: owner, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node", Operation: "task"}
	shell := old
	shell.Operation = "shell"
	shell.AgentID = "peer"
	next := s.state
	next.Policy = Policy{Revision: 3, Grants: []storeprotocol.Grant{
		{ID: 1, Revision: 1, Request: old, UserAllows: true, AgentAllows: true, ExecutorAllows: true},
		{ID: 2, Revision: 2, Request: shell, UserAllows: true, AgentAllows: true, ExecutorAllows: true},
	}, Delegations: []storeprotocol.ExecutorDelegation{{ID: 3, Revision: 3, User: owner, WorkspaceID: "ws", ExecutorID: "node", Operation: "task"}}}
	end := time.Now().UTC().Add(time.Hour)
	next.AgentAccess = map[string]bool{"ws/agent/node/task": true, "ws/peer/node/shell": false}
	next.AccessExpiry = map[string]time.Time{"ws/agent/node/task": end, "ws/peer/node/shell": end}
	next.Jobs = map[string]storeprotocol.Job{}
	for _, id := range []string{"pending", "history", "shell"} {
		auth := old
		state := storeprotocol.Pending
		if id == "history" {
			state = storeprotocol.Cancelled
		}
		if id == "shell" {
			auth = shell
		}
		next.Jobs[id] = storeprotocol.Job{Spec: storeprotocol.JobSpec{ID: id, ContentRef: id, ExecutorID: "node", Authorization: auth}, State: state}
	}
	if !next.valid() {
		t.Fatalf("dispatch=%v policy=%v job=%v auth=%v", next.validDispatch(), next.Policy.valid(), validJobSpec(next.Jobs["pending"].Spec), old.Valid())
	}
	if err := s.publish(next); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s = openTestJSON(t, path)
		p := s.state.Policy
		if p.Revision != 4 || len(p.Grants) != 1 || p.Grants[0].Request != shell || len(p.Delegations) != 0 {
			t.Fatalf("migrated policy: %+v", p)
		}
		if len(s.state.AgentAccess) != 1 || len(s.state.AccessExpiry) != 1 || !s.state.AccessExpiry["ws/peer/node/shell"].Equal(end) {
			t.Fatal("unexpected lease migration")
		}
		if len(s.agentGrants(owner, "ws", "agent")) != 0 {
			t.Fatal("old access became shell access")
		}
		if _, err := centerpolicy.Check(ctx, s, shell); !errors.Is(err, centerpolicy.ErrDenied) {
			t.Fatal(err)
		}
		if j := s.state.Jobs["pending"]; j.State != storeprotocol.Cancelled || !j.CancelRequested {
			t.Fatalf("not cancelled: %+v", j)
		}
		if s.state.Jobs["history"].Spec.Authorization != old || s.state.Jobs["shell"].State != storeprotocol.Pending {
			t.Fatal("history or shell changed")
		}
	}
	if _, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: storeprotocol.Grant{Request: old}}); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatalf("grant %v", err)
	}
	if _, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyCreate, Delegation: next.Policy.Delegations[0]}); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatalf("delegation %v", err)
	}
}
