package store

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

var _ storeprotocol.Dispatch = (*JSON)(nil)

const resultTimeout = 5 * time.Minute

func (s snapshot) validDispatch() bool {
	for id, session := range s.Sessions {
		if _, ok := s.Executors[id]; !ok || session.ExecutorID != id || session.Epoch == 0 || !validID.MatchString(session.CenterID) {
			return false
		}
	}
	for id, job := range s.Jobs {
		if _, ok := s.Executors[job.Spec.ExecutorID]; !ok || id != job.Spec.ID || !validJobSpec(job.Spec) {
			return false
		}
		switch job.State {
		case storeprotocol.Pending, storeprotocol.Cancelled:
			if job.IssuedTo != (storeprotocol.Session{}) || job.DispatchID != "" || !job.Deadline.IsZero() || !job.StartBy.IsZero() {
				return false
			}
		case storeprotocol.Claimed, storeprotocol.Accepted, storeprotocol.ResultUnknown, storeprotocol.Finished:
			current := s.Sessions[job.Spec.ExecutorID]
			if job.IssuedTo.ExecutorID != job.Spec.ExecutorID || job.IssuedTo.Epoch == 0 || job.IssuedTo.Epoch > current.Epoch ||
				(job.IssuedTo.Epoch == current.Epoch && job.IssuedTo.CenterID != current.CenterID) || job.IssuedTo.Closed || !validID.MatchString(job.DispatchID) || !validID.MatchString(job.IssuedTo.CenterID) {
				return false
			}
			if (job.State == storeprotocol.Claimed || job.State == storeprotocol.Accepted) && (job.IssuedTo != current || s.Executors[job.Spec.ExecutorID].State != storeprotocol.Active) {
				return false
			}
		default:
			return false
		}
		if !job.StartBy.IsZero() && !job.StartBy.Before(job.Deadline) {
			return false
		}
		if job.State == storeprotocol.Finished && !validJobResult(job.Result) || job.State != storeprotocol.Finished && job.Result != (storeprotocol.Result{}) {
			return false
		}
	}
	return true
}

func validJobSpec(s storeprotocol.JobSpec) bool {
	return validID.MatchString(s.ID) && validID.MatchString(s.ExecutorID) && validID.MatchString(s.ContentRef) && (s.SourceEventID == "" || (validID.MatchString(s.SourceEventID) && s.Authorization.Valid())) &&
		(s.Authorization == (centerpolicy.Request{}) || (s.Authorization.Valid() && s.Authorization.ExecutorID == s.ExecutorID))
}

func validJobResult(r storeprotocol.Result) bool {
	return r.ExitCode >= 0 && r.ExitCode <= 255 && (r.LogsRef == "" || validID.MatchString(r.LogsRef))
}

func (j *JSON) Attach(ctx context.Context, executorID, centerID string) (storeprotocol.Session, error) {
	if !validID.MatchString(executorID) || !validID.MatchString(centerID) {
		return storeprotocol.Session{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Session{}, err
	}
	if j.state.Executors[executorID].State != storeprotocol.Active {
		return storeprotocol.Session{}, storeprotocol.ErrFenced
	}
	prior := j.state.Sessions[executorID]
	if prior.Epoch == ^uint64(0) {
		return storeprotocol.Session{}, storeprotocol.ErrUnavailable
	}
	current := storeprotocol.Session{ExecutorID: executorID, CenterID: centerID, Epoch: prior.Epoch + 1}
	next := j.state
	next.Sessions = cloneMap(next.Sessions)
	next.Sessions[executorID] = current
	next.retireOffers(prior)
	if err := j.publish(next); err != nil {
		return storeprotocol.Session{}, err
	}
	return current, nil
}

// Detach fences the current connection and never disturbs a replacement.
func (j *JSON) Detach(ctx context.Context, session storeprotocol.Session) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	current := j.state.Sessions[session.ExecutorID]
	if session.Epoch == 0 || current != session || current.Closed {
		return nil
	}
	next := j.state
	next.Sessions = cloneMap(next.Sessions)
	current.Closed = true
	next.Sessions[session.ExecutorID] = current
	next.retireOffers(session)
	return j.publish(next)
}

// Expire only moves unresolved claims to unknown. It never makes a job
// runnable again and does not trust clocks supplied by clients.
func (j *JSON) Expire(ctx context.Context) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return 0, err
	}
	var count int
	now := j.now()
	next := j.state
	for id, job := range j.state.Jobs {
		if (job.State == storeprotocol.Claimed || job.State == storeprotocol.Accepted) && deadlinePassed(job, now) {
			if count == 0 {
				next.Jobs = cloneMap(j.state.Jobs)
			}
			job.State = storeprotocol.ResultUnknown
			next.Jobs[id] = job
			count++
		}
	}
	if count == 0 {
		return 0, nil
	}
	if err := j.publish(next); err != nil {
		return 0, err
	}
	return count, nil
}

func deadlinePassed(job storeprotocol.Job, now time.Time) bool {
	return job.Deadline.IsZero() || !now.Before(job.Deadline)
}

// retireOffers makes all unresolved offers from a fenced connection explicitly
// uncertain, in the same state transition that removes its access.
func (s *snapshot) retireOffers(prior storeprotocol.Session) {
	if prior.Epoch == 0 {
		return
	}
	s.Jobs = cloneMap(s.Jobs)
	for id, job := range s.Jobs {
		if job.IssuedTo == prior && (job.State == storeprotocol.Claimed || job.State == storeprotocol.Accepted) {
			job.State = storeprotocol.ResultUnknown
			s.Jobs[id] = job
		}
	}
}

func (j *JSON) Submit(ctx context.Context, spec storeprotocol.JobSpec) (storeprotocol.Job, error) {
	if !validJobSpec(spec) {
		return storeprotocol.Job{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Job{}, err
	}
	if existing, ok := j.state.Jobs[spec.ID]; ok {
		if existing.Spec != spec {
			return storeprotocol.Job{}, storeprotocol.ErrConflict
		}
		return existing, nil
	}
	if j.state.Executors[spec.ExecutorID].State != storeprotocol.Active {
		return storeprotocol.Job{}, storeprotocol.ErrFenced
	}
	return j.writeJob(storeprotocol.Job{Spec: spec, State: storeprotocol.Pending})
}

func (j *JSON) Job(ctx context.Context, id string) (storeprotocol.Job, error) {
	if !validID.MatchString(id) {
		return storeprotocol.Job{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Job{}, err
	}
	job, ok := j.state.Jobs[id]
	if !ok {
		return storeprotocol.Job{}, storeprotocol.ErrNotFound
	}
	return job, nil
}

func (j *JSON) PendingFor(ctx context.Context, session storeprotocol.Session, limit int) ([]storeprotocol.Job, error) {
	if limit < 1 || limit > 1000 {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.checkSession(ctx, session); err != nil {
		return nil, err
	}
	jobs := []storeprotocol.Job{}
	for _, job := range j.state.Jobs {
		if job.Spec.ExecutorID == session.ExecutorID && job.State == storeprotocol.Pending {
			jobs = append(jobs, job)
		}
	}
	slices.SortFunc(jobs, func(a, b storeprotocol.Job) int { return strings.Compare(a.Spec.ID, b.Spec.ID) })
	return jobs[:min(len(jobs), limit)], nil
}

func (j *JSON) Claim(ctx context.Context, session storeprotocol.Session, jobID, dispatchID string) (storeprotocol.Job, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, err := j.forSession(ctx, session, jobID, dispatchID)
	if err != nil {
		return storeprotocol.Job{}, err
	}
	if job.State != storeprotocol.Pending {
		return storeprotocol.Job{}, storeprotocol.ErrConflict
	}
	job.State, job.IssuedTo, job.DispatchID = storeprotocol.Claimed, session, dispatchID
	job.Deadline = j.now().Add(resultTimeout).UTC()
	return j.writeJob(job)
}

func (j *JSON) CheckOffer(ctx context.Context, session storeprotocol.Session, jobID, dispatchID string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, err := j.forSession(ctx, session, jobID, dispatchID)
	if err != nil {
		return err
	}
	if job.State != storeprotocol.Claimed || job.IssuedTo != session || deadlinePassed(job, j.now()) {
		return storeprotocol.ErrConflict
	}
	return nil
}

func (j *JSON) Acknowledge(ctx context.Context, session storeprotocol.Session, jobID, dispatchID string) (storeprotocol.Job, error) {
	return j.reply(ctx, session, jobID, dispatchID, storeprotocol.Accepted, storeprotocol.Result{})
}

func (j *JSON) MarkUnknown(ctx context.Context, session storeprotocol.Session, jobID, dispatchID string) (storeprotocol.Job, error) {
	return j.reply(ctx, session, jobID, dispatchID, storeprotocol.ResultUnknown, storeprotocol.Result{})
}

func (j *JSON) Finish(ctx context.Context, session storeprotocol.Session, jobID, dispatchID string, result storeprotocol.Result) (storeprotocol.Job, error) {
	if !validJobResult(result) {
		return storeprotocol.Job{}, storeprotocol.ErrInvalid
	}
	return j.reply(ctx, session, jobID, dispatchID, storeprotocol.Finished, result)
}

func (j *JSON) reply(ctx context.Context, session storeprotocol.Session, jobID, dispatchID string, state storeprotocol.JobState, result storeprotocol.Result) (storeprotocol.Job, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	job, err := j.forSession(ctx, session, jobID, dispatchID)
	if err != nil {
		return storeprotocol.Job{}, err
	}
	if job.DispatchID != dispatchID {
		return storeprotocol.Job{}, storeprotocol.ErrConflict
	}
	if job.State == state && job.Result == result {
		return job, nil
	}
	if job.State == storeprotocol.Finished || job.State == storeprotocol.Cancelled {
		return storeprotocol.Job{}, storeprotocol.ErrConflict
	}
	// A delayed ACK alone does not resolve the uncertainty. It may still
	// succeed idempotently; final results can settle the original attempt.
	if state == storeprotocol.Accepted {
		if job.State == storeprotocol.ResultUnknown {
			return job, nil
		}
		if deadlinePassed(job, j.now()) {
			job.State = storeprotocol.ResultUnknown
			return j.writeJob(job)
		}
	}
	job.State, job.Result = state, result
	return j.writeJob(job)
}

func (j *JSON) forSession(ctx context.Context, session storeprotocol.Session, id, dispatchID string) (storeprotocol.Job, error) {
	if !validID.MatchString(id) || !validID.MatchString(dispatchID) {
		return storeprotocol.Job{}, storeprotocol.ErrInvalid
	}
	if err := j.checkSession(ctx, session); err != nil {
		return storeprotocol.Job{}, err
	}
	job, ok := j.state.Jobs[id]
	if !ok || job.Spec.ExecutorID != session.ExecutorID {
		return storeprotocol.Job{}, storeprotocol.ErrNotFound
	}
	return job, nil
}

func (j *JSON) checkSession(ctx context.Context, s storeprotocol.Session) error {
	if err := j.check(ctx); err != nil {
		return err
	}
	if s.Epoch == 0 || s.Closed || j.state.Sessions[s.ExecutorID] != s || j.state.Executors[s.ExecutorID].State != storeprotocol.Active {
		return storeprotocol.ErrFenced
	}
	return nil
}

func (j *JSON) writeJob(job storeprotocol.Job) (storeprotocol.Job, error) {
	if err := j.prepareJobCompletion(job); err != nil {
		return storeprotocol.Job{}, err
	}
	next := j.state
	next.Jobs = cloneMap(next.Jobs)
	next.Jobs[job.Spec.ID] = job
	if err := j.publish(next); err != nil {
		return storeprotocol.Job{}, err
	}
	return job, nil
}

func cloneMap[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return make(map[K]V)
	}
	return maps.Clone(m)
}
