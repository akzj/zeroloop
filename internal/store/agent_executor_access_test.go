package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestDelegatedExecutorAccessControlsDiscoveryAndSubmission(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	s := openTestJSON(t, path)
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "owner"}
	if _, err := s.CreateWorkspace(ctx, owner, "ws"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"agent", "peer"} {
		if _, err := s.CreateAgent(ctx, owner, "ws", id, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	auth := centerpolicy.Request{
		User: owner, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node", Operation: centerpolicy.OperationShell,
	}
	task := auth
	task.Operation = centerpolicy.OperationTask
	directTask := storeprotocol.Grant{Request: task, UserAllows: true, AgentAllows: true, ExecutorAllows: true}
	delegation := storeprotocol.ExecutorDelegation{
		User: owner, WorkspaceID: auth.WorkspaceID, ExecutorID: auth.ExecutorID, Operation: auth.Operation,
	}
	taskRevision, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: directTask})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyCreate, Delegation: delegation})
	if err != nil {
		t.Fatal(err)
	}
	update := storeprotocol.AgentExecutorAccessUpdate{
		AgentExecutorAccessRequest: storeprotocol.AgentExecutorAccessRequest{
			Owner: owner, ChatRef: storeprotocol.ChatRef{WorkspaceID: "ws", AgentID: "agent"},
		},
		ExecutorID: "node", Operation: auth.Operation, Enabled: true, Expected: revision,
	}
	job := storeprotocol.SealedJobSubmission{
		Spec:     storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "content", Authorization: auth},
		Envelope: []byte(`{"fixture":true}`),
		Content:  centersecret.Envelope{Nonce: []byte("nonce"), Ciphertext: []byte("sealed"), WrappedKey: []byte("key")},
	}
	if _, err := s.SubmitSealedJob(ctx, job); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("submission before opt-in: %v", err)
	}
	if _, err := s.SetAgentExecutorAccess(ctx, update); err != nil {
		t.Fatal(err)
	}
	update.Operation, update.Enabled, update.Expected = centerpolicy.OperationTask, false, taskRevision
	if _, err := s.SetAgentExecutorAccess(ctx, update); err != nil {
		t.Fatal(err)
	}
	s = openTestJSON(t, path)
	scope := storeprotocol.JobScope{User: owner, WorkspaceID: "ws", AgentID: "agent"}
	nodes, err := s.ExecutorsForAgent(ctx, scope)
	if err != nil || len(nodes) != 1 || len(nodes[0].Operations) != 1 || nodes[0].Operations[0] != auth.Operation {
		t.Fatalf("discovery after reopen: %+v %v", nodes, err)
	}
	peer := auth
	peer.AgentID = "peer"
	if _, err := centerpolicy.Check(ctx, s, peer); !errors.Is(err, centerpolicy.ErrDenied) {
		t.Fatalf("permission leaked to another Agent: %v", err)
	}
	if _, err := s.SubmitSealedJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	update.Operation, update.Enabled, update.Expected = auth.Operation, false, revision
	if _, err := s.SetAgentExecutorAccess(ctx, update); err != nil {
		t.Fatal(err)
	}
	if _, err := centerpolicy.Check(ctx, s, auth); !errors.Is(err, centerpolicy.ErrDenied) {
		t.Fatalf("post-submission revocation: %v", err)
	}
	update.Enabled = true
	if _, err := s.SetAgentExecutorAccess(ctx, update); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyDelete, Expected: revision, Delegation: delegation}); err != nil {
		t.Fatal(err)
	}
	if _, err := centerpolicy.Check(ctx, s, auth); !errors.Is(err, centerpolicy.ErrDenied) {
		t.Fatalf("delegation removal: %v", err)
	}
	if _, err := s.SetAgentExecutorAccess(ctx, update); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("re-enable after administrator revocation: %v", err)
	}
	if _, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyCreate, Delegation: delegation}); err != nil {
		t.Fatal(err)
	}
	if _, err := centerpolicy.Check(ctx, s, auth); !errors.Is(err, centerpolicy.ErrDenied) {
		t.Fatalf("a recreated delegation restored old Agent access: %v", err)
	}

	if _, err := s.SetAgentExecutorAccess(ctx, update); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("an old Agent settings page wrote through the recreated delegation: %v", err)
	}

}
