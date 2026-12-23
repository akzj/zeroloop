package store

import (
	"context"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func (j *JSON) PublishJobOutput(ctx context.Context, update storeprotocol.JobOutputUpdate) (struct{}, error) {
	if !validID.MatchString(update.JobID+"-output") || !validID.MatchString(update.JobID) || !validID.MatchString(update.ExecutorID) ||
		!validID.MatchString(update.DispatchID) || update.Size <= 0 || update.Size > storeprotocol.MaxJobOutput ||
		!validSealedEnvelope(update.Envelope) {
		return struct{}{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	job, ok := j.state.Jobs[update.JobID]
	if !ok || job.Spec.ExecutorID != update.ExecutorID || job.DispatchID != update.DispatchID {
		return struct{}{}, storeprotocol.ErrNotFound
	}
	if job.State != storeprotocol.Accepted || j.state.Sessions[update.ExecutorID] != job.IssuedTo || deadlinePassed(job, j.now()) {
		return struct{}{}, storeprotocol.ErrConflict
	}
	if update.Size <= job.OutputBytes {
		return struct{}{}, nil
	}
	if _, exists := j.state.Sealed[update.JobID+"-output"]; exists && job.OutputBytes == 0 {
		return struct{}{}, storeprotocol.ErrConflict
	}
	next := j.state
	next.Jobs = cloneMap(next.Jobs)
	next.Sealed = cloneMap(next.Sealed)
	job.OutputBytes = update.Size
	next.Jobs[update.JobID] = job
	next.Sealed[update.JobID+"-output"] = cloneSealed(update.Envelope)
	return struct{}{}, j.publish(next)
}

func (j *JSON) ReadAgentJob(ctx context.Context, q storeprotocol.JobReadRequest) (storeprotocol.JobRead, error) {
	if !validJobScope(q.Scope) || q.Scope.ExecutorID == "" || !validID.MatchString(q.ID) {
		return storeprotocol.JobRead{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.JobRead{}, err
	}
	job, ok := j.state.Jobs[q.ID]
	if !ok || !q.Scope.Owns(job) {
		return storeprotocol.JobRead{}, storeprotocol.ErrNotFound
	}
	key := job.Result.LogsRef
	if job.Spec.Authorization.Operation == centerpolicy.OperationShell {
		key = ""
	}
	if job.OutputBytes > 0 {
		key = q.ID + "-output"
	}
	out := storeprotocol.JobRead{Job: job}
	if env, ok := j.state.Sealed[key]; ok {
		copy := cloneSealed(env)
		out.Output = &copy
	}
	return out, nil
}

func validJobScope(s storeprotocol.JobScope) bool {
	return validSubject(s.User) && validID.MatchString(s.WorkspaceID) && validID.MatchString(s.AgentID) &&
		(s.ExecutorID == "" || validID.MatchString(s.ExecutorID))
}

func (j *JSON) JobsForAgent(ctx context.Context, scope storeprotocol.JobScope) ([]storeprotocol.Job, error) {
	if !validJobScope(scope) || scope.ExecutorID == "" {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	out := []storeprotocol.Job{}
	for _, job := range j.state.Jobs {
		if scope.Owns(job) {
			out = append(out, job)
		}
	}
	slices.SortFunc(out, func(a, b storeprotocol.Job) int { return strings.Compare(a.Spec.ID, b.Spec.ID) })
	return out, nil
}

func (j *JSON) ExecutorsForAgent(ctx context.Context, scope storeprotocol.JobScope) ([]storeprotocol.AvailableExecutor, error) {
	if !validJobScope(scope) {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	allowed := map[string]storeprotocol.AvailableExecutor{}
	for _, grant := range j.state.Policy.Grants {
		r := grant.Request
		node := j.state.Executors[r.ExecutorID]
		if r.User != scope.User || r.WorkspaceID != scope.WorkspaceID || r.AgentID != scope.AgentID ||
			!grant.UserAllows || !grant.AgentAllows || !grant.ExecutorAllows || node.State != storeprotocol.Active {
			continue
		}
		connection := j.state.Sessions[node.ID]
		executor := allowed[node.ID]
		executor.ID, executor.Name = node.ID, node.Name
		executor.Online = connection.Epoch != 0 && !connection.Closed
		executor.Operations = append(executor.Operations, r.Operation)
		allowed[node.ID] = executor
	}
	out := make([]storeprotocol.AvailableExecutor, 0, len(allowed))
	for _, executor := range allowed {
		slices.Sort(executor.Operations)
		out = append(out, executor)
	}
	slices.SortFunc(out, func(a, b storeprotocol.AvailableExecutor) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (j *JSON) CancelAgentJob(ctx context.Context, scope storeprotocol.JobScope, id string) (storeprotocol.Job, error) {
	if !validJobScope(scope) || scope.ExecutorID == "" || !validID.MatchString(id) {
		return storeprotocol.Job{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Job{}, err
	}
	job, ok := j.state.Jobs[id]
	if !ok || !scope.Owns(job) {
		return storeprotocol.Job{}, storeprotocol.ErrNotFound
	}
	if job.CancelRequested || job.State == storeprotocol.Finished || job.State == storeprotocol.Cancelled {
		return job, nil
	}
	job.CancelRequested = true
	if job.State == storeprotocol.Pending {
		job.State = storeprotocol.Cancelled
	}
	return j.writeJob(job)
}

// ListJobsForUser returns a copy of jobs whose Spec.Authorization.User matches,
// sorted by job ID.
func (j *JSON) ListJobsForUser(ctx context.Context, user centerpolicy.Subject) ([]storeprotocol.Job, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	out := make([]storeprotocol.Job, 0)
	for _, job := range j.state.Jobs {
		if job.Spec.Authorization.User == user {
			out = append(out, job)
		}
	}
	slices.SortFunc(out, func(a, b storeprotocol.Job) int { return strings.Compare(a.Spec.ID, b.Spec.ID) })
	return out, nil
}
