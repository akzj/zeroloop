// Package centerpolicy evaluates end-user, Agent and Executor grants separately
// from node certificate authentication. It does not mint execution permission.
package centerpolicy

import (
	"context"
	"errors"
	"regexp"
)

const (
	OperationTask  = "task"
	OperationShell = "shell"
)

var (
	ErrDenied      = errors.New("execution not authorized")
	ErrUnavailable = errors.New("authoritative policy unavailable")
	identifier     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)
)

// Subject must be taken from a verified user request or explicit delegation,
// and never from an Executor report, model output or client-supplied claim.
type Subject struct{ Issuer, ID string }

type Request struct {
	User                                        Subject
	WorkspaceID, AgentID, ExecutorID, Operation string
}

// Evaluation must be computed by the policy authority against one coherent
// revision, not several independently cached reads. A default/unknown value
// denies. Executor is the immutable registered ID, not its human name.
type Evaluation struct {
	Request                                 Request
	Revision                                uint64
	UserAllows, AgentAllows, ExecutorAllows bool
}

type Authority interface {
	EvaluateExecution(context.Context, Request) (Evaluation, error)
}

// Check returns a revision for audit only. Call again at the actual dispatch
// and launch boundaries. This function grants no durable capability or lease.
func Check(ctx context.Context, a Authority, r Request) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if a == nil || !r.Valid() {
		return 0, ErrDenied
	}
	v, err := a.EvaluateExecution(ctx, r)
	if err != nil {
		return 0, ErrUnavailable
	}
	if v.Revision == 0 || v.Request != r || !v.UserAllows || !v.AgentAllows || !v.ExecutorAllows {
		return 0, ErrDenied
	}
	return v.Revision, nil
}

func (r Request) Valid() bool {
	return r.User.Issuer != "" && r.User.ID != "" && len(r.User.Issuer) <= 2048 && len(r.User.ID) <= 255 &&
		identifier.MatchString(r.WorkspaceID) && identifier.MatchString(r.AgentID) &&
		identifier.MatchString(r.ExecutorID) && identifier.MatchString(r.Operation)
}
