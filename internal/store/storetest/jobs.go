// Package storetest provides authorized job fixtures for dispatch tests.
package storetest

import (
	"context"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func Grant(t *testing.T, store interface {
	ChangePolicyGrant(context.Context, storeprotocol.PolicyGrantChange) (uint64, error)
}, executor string) centerpolicy.Request {
	t.Helper()
	req := centerpolicy.Request{
		User:        centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"},
		WorkspaceID: "ws", AgentID: "agent", ExecutorID: executor, Operation: "shell",
	}
	if _, err := store.ChangePolicyGrant(t.Context(), storeprotocol.PolicyGrantChange{
		Action: storeprotocol.PolicyCreate,
		Grant:  storeprotocol.Grant{Request: req, UserAllows: true, AgentAllows: true, ExecutorAllows: true},
	}); err != nil {
		t.Fatal(err)
	}
	return req
}

func Submission(spec storeprotocol.JobSpec) storeprotocol.SealedJobSubmission {
	return storeprotocol.SealedJobSubmission{
		Spec: spec, Envelope: []byte(`{"fixture":true}`),
		Content: centersecret.Envelope{Nonce: []byte("nonce"), Ciphertext: []byte("sealed"), WrappedKey: []byte("key")},
	}
}
