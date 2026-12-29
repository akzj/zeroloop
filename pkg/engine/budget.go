package engine

import (
	"context"
	"time"
)

// The synchronous inference and compaction adapters share the current run.
// Preserve a refusal even when a provider SDK translates transport errors.
type budgetKey struct{}
type budgetState struct {
	started, retry time.Time
	reason         string
}

func runBudget(ctx context.Context) *budgetState {
	b, _ := ctx.Value(budgetKey{}).(*budgetState)
	return b
}
func RunStarted(ctx context.Context) time.Time {
	if b := runBudget(ctx); b != nil {
		return b.started
	}
	return time.Time{}
}
func PauseBudget(ctx context.Context, reason string, retry time.Time) {
	if b := runBudget(ctx); b != nil && b.reason == "" {
		b.reason, b.retry = reason, retry
	}
}
func BudgetPaused(ctx context.Context) bool { b := runBudget(ctx); return b != nil && b.reason != "" }

// Reserve a slot only after fetching policy, outside both runtime locks.
// Back off crowded ready entries so later Workspaces get scanned as well.
func (e *engine) admit(ref AgentRef, a *agent) bool {
	if e.options.WorkspaceLimit == nil {
		return true
	}
	limit, err := e.options.WorkspaceLimit(e.ctx, ref)
	e.mu.Lock()
	count := 0
	for key, other := range e.agents {
		if key.WorkspaceID == ref.WorkspaceID && other.admitted {
			count++
		}
	}
	a.admitted = err == nil && (limit == 0 || count < limit)
	ok := a.admitted
	e.mu.Unlock()
	if ok {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	record, err := e.options.Store.Load(e.ctx, ref)
	if err == nil {
		cp := record.Checkpoint
		if (cp.State != Stopped || cp.StopReason != "" && !cp.RetryAfter.IsZero()) && time.Now().After(cp.RetryAfter) {
			cp.RetryAfter = time.Now().UTC().Add(2 * time.Second)
			_, _ = e.options.Store.Commit(e.ctx, ref, record.Revision, cp, nil)
		}
	}
	return false
}
