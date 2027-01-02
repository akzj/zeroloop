package store

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/event"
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
	next.Jobs[job.Spec.ID] = job
	next.Sealed[update.JobID+"-output"] = cloneSealed(update.Envelope)
	return struct{}{}, j.publish(next, jobChange(job, event.JobOutputUpdated))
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

func (j *JSON) JobsForAgent(ctx context.Context, q storeprotocol.AgentJobsRequest) (storeprotocol.JobPage, error) {
	if !validJobScope(q.Scope) || q.Scope.ExecutorID == "" {
		return storeprotocol.JobPage{}, storeprotocol.ErrInvalid
	}
	return j.listJobs(ctx, q.After, nil, q.Scope.Owns)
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
	return j.executorsForAgent(scope), nil
}

func (j *JSON) WorkerExecutors(ctx context.Context, worker string, origin storeprotocol.ChatOrigin) ([]storeprotocol.AvailableExecutor, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	origin.WorkerID = worker
	if j.state.AuthorityKeys[worker] == ([32]byte{}) || !j.state.nodeActive(centeridentity.Node{Role: centeridentity.Worker, ID: worker}) {
		return nil, storeprotocol.ErrFenced
	}
	scope, err := j.resolveAgentScope(origin)
	if err != nil {
		return nil, err
	}
	return j.executorsForAgent(scope), nil
}

func (j *JSON) executorsForAgent(scope storeprotocol.JobScope) []storeprotocol.AvailableExecutor {
	allowed := map[string]storeprotocol.AvailableExecutor{}
	for k, grant := range j.agentGrants(scope.User, scope.WorkspaceID, scope.AgentID) {
		node := j.state.Executors[k.executorID]
		if !grant.allows() || node.State != storeprotocol.Active {
			continue
		}
		connection := j.state.Sessions[node.ID]
		executor := allowed[node.ID]
		executor.ID, executor.Name = node.ID, node.Name
		profile := j.state.ExecutorProfiles[node.ID]
		executor.Environment, executor.Purpose = profile.Environment, profile.Purpose
		if end := j.state.AccessExpiry[grant.effectiveKey(k, scope.WorkspaceID, scope.AgentID)]; !end.IsZero() {
			if executor.ExpiresAt == nil {
				executor.ExpiresAt = map[string]time.Time{}
			}
			executor.ExpiresAt[k.operation] = end
		}
		executor.Online = connection.Epoch != 0 && !connection.Closed
		executor.Operations = append(executor.Operations, k.operation)
		allowed[node.ID] = executor
	}
	out := make([]storeprotocol.AvailableExecutor, 0, len(allowed))
	for _, executor := range allowed {
		slices.Sort(executor.Operations)
		out = append(out, executor)
	}
	slices.SortFunc(out, func(a, b storeprotocol.AvailableExecutor) int { return strings.Compare(a.ID, b.ID) })
	return out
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
	ws, err := j.readWorkspace(scope.WorkspaceID)
	if err != nil {
		return storeprotocol.Job{}, err
	}
	if ws.Agents[scope.AgentID].Lifecycle != storeprotocol.ActiveAgent {
		return storeprotocol.Job{}, storeprotocol.ErrConflict
	}
	if job.CancelRequested || !activeJob(job) {
		return job, nil
	}
	job.CancelRequested = true
	if job.State == storeprotocol.Pending {
		job.State = storeprotocol.Cancelled
	}
	return j.writeJob(job)
}

func (j *JSON) ListJobsForUser(ctx context.Context, q storeprotocol.JobsForUserRequest) (storeprotocol.JobPage, error) {
	if !validSubject(q.User) {
		return storeprotocol.JobPage{}, storeprotocol.ErrInvalid
	}
	for _, id := range []string{q.WorkspaceID, q.AgentID, q.ExecutorID} {
		if id != "" && !validID.MatchString(id) {
			return storeprotocol.JobPage{}, storeprotocol.ErrInvalid
		}
	}
	var scope *storeprotocol.JobScope
	if q.Unresolved {
		scope = &storeprotocol.JobScope{User: q.User, WorkspaceID: q.WorkspaceID, AgentID: q.AgentID}
		if !validJobScope(*scope) {
			return storeprotocol.JobPage{}, storeprotocol.ErrInvalid
		}
	}
	return j.listJobs(ctx, q.After, scope, func(job storeprotocol.Job) bool {
		r := job.Spec.Authorization
		return (!q.Unresolved || activeJob(job) || job.State == storeprotocol.ResultUnknown) && r.User == q.User && (q.WorkspaceID == "" || r.WorkspaceID == q.WorkspaceID) &&
			(q.AgentID == "" || r.AgentID == q.AgentID) && (q.ExecutorID == "" || r.ExecutorID == q.ExecutorID)
	})
}

func (j *JSON) listJobs(ctx context.Context, after string, unresolved *storeprotocol.JobScope, matches func(storeprotocol.Job) bool) (storeprotocol.JobPage, error) {
	if after != "" && !validID.MatchString(after) {
		return storeprotocol.JobPage{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.JobPage{}, err
	}
	const limit = 50
	ids := make([]string, 0)
	if unresolved != nil {
		for id := range j.unresolved[*unresolved] {
			if id > after && matches(j.state.Jobs[id]) {
				ids = append(ids, id)
			}
		}
	} else {
		for id, job := range j.state.Jobs {
			if id > after && matches(job) {
				ids = append(ids, id)
			}
		}
	}
	slices.Sort(ids)
	page := storeprotocol.JobPage{Jobs: make([]storeprotocol.Job, 0, min(len(ids), limit))}
	if len(ids) > limit {
		page.Next = ids[limit-1]
		ids = ids[:limit]
	}
	for _, id := range ids {
		page.Jobs = append(page.Jobs, j.state.Jobs[id])
	}
	return page, nil
}

// ListReadyExecutors scans once per page across all current sessions of a Center.
// Session changes during pagination are reconciled by the next pass.
func (j *JSON) ListReadyExecutors(ctx context.Context, q storeprotocol.ReadyExecutorsRequest) (storeprotocol.ReadyExecutorsPage, error) {
	var page storeprotocol.ReadyExecutorsPage
	if !validID.MatchString(q.CenterID) || q.After != "" && !validID.MatchString(q.After) {
		return page, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	if err := j.check(ctx); err != nil {
		j.mu.Unlock()
		return page, err
	}
	for id, jobs := range j.active {
		s := j.state.Sessions[id]
		if id <= q.After || s.CenterID != q.CenterID || s.Closed || j.state.Executors[id].State != storeprotocol.Active {
			continue
		}
		for key := range jobs {
			job := j.state.Jobs[key]
			if job.State == storeprotocol.Pending && !job.CancelRequested {
				page.IDs = append(page.IDs, id)
				break
			}
		}
	}
	j.mu.Unlock()
	slices.Sort(page.IDs)
	if len(page.IDs) > 512 {
		page.IDs = page.IDs[:512]
		page.Next = page.IDs[511]
	}
	return page, nil
}

func activeJob(job storeprotocol.Job) bool {
	return job.State == storeprotocol.Pending || job.State == storeprotocol.Claimed || job.State == storeprotocol.Accepted
}

// CancelActiveJobs selects the whole Agent under the dispatch lock, independently
// of browser pagination and the current grants for submitting new work.
func (j *JSON) CancelActiveJobs(ctx context.Context, scope storeprotocol.JobScope) (storeprotocol.CancelSummary, error) {
	var summary storeprotocol.CancelSummary
	if !validJobScope(scope) || scope.ExecutorID != "" {
		return summary, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return summary, err
	}
	scope.PeerDepth = 0
	if len(j.unresolved[scope]) == 0 {
		return summary, nil
	}
	ws, err := j.readWorkspace(scope.WorkspaceID)
	if err != nil {
		return summary, err
	}
	if ws.Owner != scope.User {
		return summary, storeprotocol.ErrNotFound
	}
	if ws.Agents[scope.AgentID].Lifecycle != storeprotocol.ActiveAgent {
		return summary, storeprotocol.ErrConflict
	}
	next := j.state
	var changes []event.Event
	for id := range j.unresolved[scope] {
		job := j.state.Jobs[id]
		if !scope.Owns(job) {
			continue
		}
		if job.State == storeprotocol.ResultUnknown {
			summary.Unknown++
			continue
		}
		if !activeJob(job) {
			continue
		}
		if job.State == storeprotocol.Pending {
			job.State = storeprotocol.Cancelled
			summary.Cancelled++
		} else {
			summary.Cancelling++
			if job.CancelRequested {
				continue
			}
		}
		job.CancelRequested = true
		if len(changes) == 0 {
			next.Jobs = cloneMap(next.Jobs)
		}
		next.Jobs[id] = job
		changes = append(changes, jobChange(job, event.JobStateChanged), jobChange(job, event.JobCancelRequested))
	}
	if len(changes) == 0 {
		return summary, nil
	}
	if err := j.publish(next, changes...); err != nil {
		return storeprotocol.CancelSummary{}, err
	}
	return summary, nil
}
