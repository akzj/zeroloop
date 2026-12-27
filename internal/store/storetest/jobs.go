// Package storetest provides authorized job fixtures for dispatch tests.
package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type AccessStore interface {
	storeprotocol.Chat
	storeprotocol.AgentAccess
	ChangePolicyDelegation(context.Context, storeprotocol.PolicyDelegationChange) (uint64, error)
}

func Authorize(t *testing.T, s AccessStore, r centerpolicy.Request) uint64 {
	t.Helper()
	ctx := t.Context()
	if _, err := s.CreateWorkspace(ctx, r.User, r.WorkspaceID); err != nil && !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := s.CreateAgent(ctx, r.User, r.WorkspaceID, r.AgentID, r.AgentID); err != nil && !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatal(err)
	}
	rev, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyCreate, Delegation: storeprotocol.ExecutorDelegation{User: r.User, ExecutorID: r.ExecutorID, Operation: r.Operation}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.SetAgentExecutorAccess(ctx, storeprotocol.AgentExecutorAccessUpdate{AgentExecutorAccessRequest: storeprotocol.AgentExecutorAccessRequest{Owner: r.User, ChatRef: storeprotocol.ChatRef{WorkspaceID: r.WorkspaceID, AgentID: r.AgentID}}, Expected: rev, Enabled: true, ExecutorID: r.ExecutorID, Operation: r.Operation})
	if err != nil {
		t.Fatal(err)
	}
	return rev
}
func Grant(t *testing.T, store AccessStore, executor string) centerpolicy.Request {
	req := centerpolicy.Request{User: centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"}, WorkspaceID: "ws", AgentID: "agent", ExecutorID: executor, Operation: "shell"}
	Authorize(t, store, req)
	return req
}

func Submission(spec storeprotocol.JobSpec) storeprotocol.SealedJobSubmission {
	return storeprotocol.SealedJobSubmission{
		Spec: spec, Envelope: []byte(`{"fixture":true}`),
		Content: centersecret.Envelope{Nonce: []byte("nonce"), Ciphertext: []byte("sealed"), WrappedKey: []byte("key")},
	}
}
