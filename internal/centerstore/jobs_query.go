package centerstore

import (
	"context"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
)

type JobScope struct {
	User        centerpolicy.Subject `json:"user"`
	WorkspaceID string               `json:"workspace_id"`
	AgentID     string               `json:"agent_id"`
	ExecutorID  string               `json:"executor_id,omitempty"`
	TurnID      string               `json:"-"`
	PeerDepth   int                  `json:"-"`
}

func (s JobScope) Owns(job Job) bool {
	a := job.Spec.Authorization
	return a.User == s.User && a.WorkspaceID == s.WorkspaceID && a.AgentID == s.AgentID &&
		(s.ExecutorID == "" || s.ExecutorID == job.Spec.ExecutorID)
}

type AvailableExecutor struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Online     bool     `json:"online"`
	Operations []string `json:"operations"`
}

type JobTools interface {
	JobsForAgent(context.Context, JobScope) ([]Job, error)
	ExecutorsForAgent(context.Context, JobScope) ([]AvailableExecutor, error)
	CancelAgentJob(context.Context, JobScope, string) (Job, error)
	PublishJobOutput(context.Context, JobOutputUpdate) (struct{}, error)
	ReadAgentJob(context.Context, JobReadRequest) (JobRead, error)
}

const MaxJobOutput = 64 << 10

type JobOutputUpdate struct {
	ExecutorID string
	JobID      string
	DispatchID string
	Size       int
	Envelope   centersecret.Envelope
}

type JobReadRequest struct {
	Scope JobScope
	ID    string
}

type JobRead struct {
	Job    Job                    `json:"job"`
	Output *centersecret.Envelope `json:"output,omitempty"`
}

func (j *JSON) PublishJobOutput(ctx context.Context, update JobOutputUpdate) (struct{}, error) {
	if !validID.MatchString(update.JobID+"-output") || !validID.MatchString(update.JobID) || !validID.MatchString(update.ExecutorID) ||
		!validID.MatchString(update.DispatchID) || update.Size <= 0 || update.Size > MaxJobOutput ||
		!validSealedEnvelope(update.Envelope) {
		return struct{}{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	job, ok := j.state.Jobs[update.JobID]
	if !ok || job.Spec.ExecutorID != update.ExecutorID || job.DispatchID != update.DispatchID {
		return struct{}{}, ErrNotFound
	}
	if job.State != Accepted || j.state.Sessions[update.ExecutorID] != job.IssuedTo || deadlinePassed(job, j.now()) {
		return struct{}{}, ErrConflict
	}
	if update.Size <= job.OutputBytes {
		return struct{}{}, nil
	}
	if _, exists := j.state.Sealed[update.JobID+"-output"]; exists && job.OutputBytes == 0 {
		return struct{}{}, ErrConflict
	}
	next := j.state
	next.Jobs = cloneMap(next.Jobs)
	next.Sealed = cloneMap(next.Sealed)
	job.OutputBytes = update.Size
	next.Jobs[update.JobID] = job
	next.Sealed[update.JobID+"-output"] = cloneSealed(update.Envelope)
	return struct{}{}, j.publish(next)
}

func (j *JSON) ReadAgentJob(ctx context.Context, q JobReadRequest) (JobRead, error) {
	if !q.Scope.valid() || q.Scope.ExecutorID == "" || !validID.MatchString(q.ID) {
		return JobRead{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return JobRead{}, err
	}
	job, ok := j.state.Jobs[q.ID]
	if !ok || !q.Scope.Owns(job) {
		return JobRead{}, ErrNotFound
	}
	key := job.Result.LogsRef
	if job.Spec.Authorization.Operation == "shell" {
		key = ""
	}
	if job.OutputBytes > 0 {
		key = q.ID + "-output"
	}
	out := JobRead{Job: job}
	if env, ok := j.state.Sealed[key]; ok {
		copy := cloneSealed(env)
		out.Output = &copy
	}
	return out, nil
}

func (s JobScope) valid() bool {
	return validSubject(s.User) && validID.MatchString(s.WorkspaceID) && validID.MatchString(s.AgentID) &&
		(s.ExecutorID == "" || validID.MatchString(s.ExecutorID))
}

func (j *JSON) JobsForAgent(ctx context.Context, scope JobScope) ([]Job, error) {
	if !scope.valid() || scope.ExecutorID == "" {
		return nil, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	out := []Job{}
	for _, job := range j.state.Jobs {
		if scope.Owns(job) {
			out = append(out, job)
		}
	}
	slices.SortFunc(out, func(a, b Job) int { return strings.Compare(a.Spec.ID, b.Spec.ID) })
	return out, nil
}

func (j *JSON) ExecutorsForAgent(ctx context.Context, scope JobScope) ([]AvailableExecutor, error) {
	if !scope.valid() {
		return nil, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	allowed := map[string]AvailableExecutor{}
	for _, grant := range j.state.Policy.Grants {
		r := grant.Request
		node := j.state.Executors[r.ExecutorID]
		if r.User != scope.User || r.WorkspaceID != scope.WorkspaceID || r.AgentID != scope.AgentID ||
			!grant.UserAllows || !grant.AgentAllows || !grant.ExecutorAllows || node.State != Active {
			continue
		}
		connection := j.state.Sessions[node.ID]
		executor := allowed[node.ID]
		executor.ID, executor.Name = node.ID, node.Name
		executor.Online = connection.Epoch != 0 && !connection.Closed
		executor.Operations = append(executor.Operations, r.Operation)
		allowed[node.ID] = executor
	}
	out := make([]AvailableExecutor, 0, len(allowed))
	for _, executor := range allowed {
		slices.Sort(executor.Operations)
		out = append(out, executor)
	}
	slices.SortFunc(out, func(a, b AvailableExecutor) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (j *JSON) CancelAgentJob(ctx context.Context, scope JobScope, id string) (Job, error) {
	if !scope.valid() || scope.ExecutorID == "" || !validID.MatchString(id) {
		return Job{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Job{}, err
	}
	job, ok := j.state.Jobs[id]
	if !ok || !scope.Owns(job) {
		return Job{}, ErrNotFound
	}
	if job.CancelRequested || job.State == Finished || job.State == Cancelled {
		return job, nil
	}
	job.CancelRequested = true
	if job.State == Pending {
		job.State = Cancelled
	}
	return j.writeJob(job)
}

// ListJobsForUser returns a copy of jobs whose Spec.Authorization.User matches,
// sorted by job ID.
func (j *JSON) ListJobsForUser(ctx context.Context, user centerpolicy.Subject) ([]Job, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	out := make([]Job, 0)
	for _, job := range j.state.Jobs {
		if job.Spec.Authorization.User == user {
			out = append(out, job)
		}
	}
	slices.SortFunc(out, func(a, b Job) int { return strings.Compare(a.Spec.ID, b.Spec.ID) })
	return out, nil
}
