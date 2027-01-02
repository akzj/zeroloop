package store

import (
	"errors"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestTeamIsolationAndLeases(t *testing.T) {
	s, q := usageFixture(t)
	ctx := t.Context()
	p := sp.StoredProfile{LLMProfile: sp.LLMProfile{ID: "flash", Model: sp.DeepSeekFlashModel}, Sealed: make([]byte, 48)}
	if _, err := s.Profiles(ctx, sp.ProfileQuery{Owner: q.Owner, Save: &p}); err != nil {
		t.Fatal(err)
	}
	req := sp.ChatAgentCreateRequest{Owner: q.Owner, WorkspaceID: "ws", Name: "engine", Spawn: &sp.SpawnRequest{Origin: sp.ChatOrigin{ChatRef: q.ChatRef, WorkerID: "node", EventID: "in"}, DeliveryID: "1", Task: "inspect"}}
	if _, err := s.CreateAgentWithProfile(ctx, req); !errors.Is(err, sp.ErrFenced) {
		t.Fatal(err)
	}
	edit := sp.AgentEdit{Name: "agent", PreviousName: "agent", Target: p.LLMProfile, ChildProfile: &p.ID}
	update := func(share bool) {
		t.Helper()
		edit.ShareExecutors = share
		a, e := s.Profiles(ctx, sp.ProfileQuery{Owner: q.Owner, Ref: q.ChatRef, Edit: &edit})
		if e != nil {
			t.Fatal(e)
		}
		edit.BindingVersion = a.Agent.BindingVersion
	}
	update(false)
	child, err := s.CreateAgentWithProfile(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	s, err = OpenJSON(s.path)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.CreateAgentWithProfile(ctx, req)
	if err != nil || child.ID != again.ID || child.ParentID != "a" || child.ChildProfile != "" {
		t.Fatal(again, err)
	}
	msgs, err := s.ListMessages(ctx, q.Owner, "ws", child.ID, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Text != "inspect" {
		t.Fatal(msgs, err)
	}
	nested := sp.AgentEdit{Name: "engine", PreviousName: "engine", Target: p.LLMProfile, ChildProfile: &p.ID}
	if _, err = s.Profiles(ctx, sp.ProfileQuery{Owner: q.Owner, Ref: sp.ChatRef{WorkspaceID: "ws", AgentID: child.ID}, Edit: &nested}); !errors.Is(err, sp.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err = s.RegisterExecutor(ctx, "admin", "machine", "machine"); err != nil {
		t.Fatal(err)
	}
	rev, err := s.ChangePolicyDelegation(ctx, sp.PolicyDelegationChange{Action: sp.PolicyCreate, Delegation: sp.ExecutorDelegation{User: q.Owner, ExecutorID: "machine", Operation: centerpolicy.OperationShell}})
	if err != nil {
		t.Fatal(err)
	}
	grant := sp.AgentExecutorAccessUpdate{AgentExecutorAccessRequest: sp.AgentExecutorAccessRequest{Owner: q.Owner, ChatRef: q.ChatRef}, ExecutorID: "machine", Operation: centerpolicy.OperationShell, Enabled: true, Expected: rev, DurationMinutes: 15}
	apply := func() {
		t.Helper()
		if _, e := s.SetAgentExecutorAccess(ctx, grant); e != nil {
			t.Fatal(e)
		}
	}
	check := func(want bool) {
		t.Helper()
		auth := centerpolicy.Request{User: q.Owner, WorkspaceID: "ws", AgentID: child.ID, ExecutorID: "machine", Operation: centerpolicy.OperationShell}
		ev, e := s.EvaluateExecution(ctx, auth)
		if e != nil || ev.AgentAllows != want || s.expiredAccess(auth, s.now()) == want {
			t.Fatalf("want access %v: %+v %v", want, ev, e)
		}
	}
	apply()
	check(false)
	update(true)
	check(true)
	update(false)
	check(false)
	update(true)
	grant.Enabled = false
	grant.DurationMinutes = 0
	apply()
	check(false)
	grant.Enabled = true
	apply()
	check(true)
	grant.AgentID = child.ID
	grant.Enabled = false
	apply()
	check(false)
}
