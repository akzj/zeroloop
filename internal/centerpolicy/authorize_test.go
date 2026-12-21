package centerpolicy

import (
	"context"
	"errors"
	"testing"
)

type authorityFunc func(context.Context, Request) (Evaluation, error)

func (f authorityFunc) EvaluateExecution(ctx context.Context, r Request) (Evaluation, error) {
	return f(ctx, r)
}

func TestAuthorizationRequiresAllThreeAndCurrentState(t *testing.T) {
	ctx := t.Context()
	r := Request{User: Subject{Issuer: "https://issuer.fixture", ID: "user-a"}, WorkspaceID: "test", AgentID: "inspect", ExecutorID: "node-a", Operation: "diagnose"}
	for i := 0; i < 8; i++ {
		a := authorityFunc(func(_ context.Context, q Request) (Evaluation, error) {
			return Evaluation{Request: q, Revision: 4, UserAllows: i&1 != 0, AgentAllows: i&2 != 0, ExecutorAllows: i&4 != 0}, nil
		})
		rev, err := Check(ctx, a, r)
		if i == 7 {
			if err != nil || rev != 4 {
				t.Fatalf("all grants: %d %v", rev, err)
			}
		} else if !errors.Is(err, ErrDenied) {
			t.Errorf("grants %03b: %v", i, err)
		}
	}
	allow := true
	a := authorityFunc(func(_ context.Context, q Request) (Evaluation, error) {
		return Evaluation{Request: q, Revision: 5, UserAllows: allow, AgentAllows: true, ExecutorAllows: true}, nil
	})
	if _, err := Check(ctx, a, r); err != nil {
		t.Fatal(err)
	}
	allow = false
	if _, err := Check(ctx, a, r); !errors.Is(err, ErrDenied) {
		t.Fatalf("user revoke: %v", err)
	}
	mismatch := authorityFunc(func(_ context.Context, q Request) (Evaluation, error) {
		q.ExecutorID = "replacement"
		return Evaluation{Request: q, Revision: 6, UserAllows: true, AgentAllows: true, ExecutorAllows: true}, nil
	})
	if _, err := Check(ctx, mismatch, r); !errors.Is(err, ErrDenied) {
		t.Fatalf("different target identity: %v", err)
	}
	unavailable := authorityFunc(func(context.Context, Request) (Evaluation, error) { return Evaluation{}, errors.New("fixture failed") })
	if _, err := Check(ctx, unavailable, r); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("policy offline: %v", err)
	}
}
