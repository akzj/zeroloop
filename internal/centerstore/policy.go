package centerstore

import (
	"context"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

// Policy is a development snapshot of explicitly authorized combinations,
// written only by a trusted administrative path. No wildcard grants.
type Policy struct {
	Revision uint64  `json:"revision"`
	Grants   []Grant `json:"grants"`
}

type Grant struct {
	Request        centerpolicy.Request `json:"request"`
	UserAllows     bool                 `json:"user_allows"`
	AgentAllows    bool                 `json:"agent_allows"`
	ExecutorAllows bool                 `json:"executor_allows"`
}

var _ centerpolicy.Authority = (*JSON)(nil)

// ReplacePolicy uses a conditional change so stale admin edits cannot undo a
// revocation. No network route invokes it in this development slice.
func (j *JSON) ReplacePolicy(ctx context.Context, previous uint64, grants []Grant) (uint64, error) {
	if previous == ^uint64(0) {
		return 0, ErrInvalid
	}
	p := Policy{Revision: previous + 1, Grants: append([]Grant(nil), grants...)}
	if !p.valid() {
		return 0, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return 0, err
	}
	if j.state.Policy.Revision != previous {
		return 0, ErrConflict
	}
	for _, g := range p.Grants {
		if j.state.Executors[g.Request.ExecutorID].State != Active {
			return 0, ErrFenced
		}
	}
	next := j.state
	next.Policy = p
	if err := j.publish(next); err != nil {
		return 0, err
	}
	return p.Revision, nil
}

func (j *JSON) EvaluateExecution(ctx context.Context, r centerpolicy.Request) (centerpolicy.Evaluation, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centerpolicy.Evaluation{}, err
	}
	e := centerpolicy.Evaluation{Request: r, Revision: j.state.Policy.Revision}
	if j.state.Executors[r.ExecutorID].State != Active {
		return e, nil
	}
	for _, g := range j.state.Policy.Grants {
		if g.Request == r {
			e.UserAllows, e.AgentAllows, e.ExecutorAllows = g.UserAllows, g.AgentAllows, g.ExecutorAllows
			break
		}
	}
	return e, nil
}

func (p Policy) valid() bool {
	if len(p.Grants) > 10000 || (p.Revision == 0 && len(p.Grants) != 0) {
		return false
	}
	seen := make(map[centerpolicy.Request]bool, len(p.Grants))
	for _, g := range p.Grants {
		if !g.Request.Valid() || seen[g.Request] {
			return false
		}
		seen[g.Request] = true
	}
	return true
}
