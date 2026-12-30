package store

import (
	"context"
	"maps"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/event"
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
	return s.TimeoutSec >= 0 && s.TimeoutSec <= 7200 && validID.MatchString(s.ID) && validID.MatchString(s.ExecutorID) && validID.MatchString(s.ContentRef) && (s.SourceEventID == "" || (validID.MatchString(s.SourceEventID) && s.Authorization.Valid())) &&
		(s.Authorization == (centerpolicy.Request{}) || (s.Authorization.Valid() && s.Authorization.ExecutorID == s.ExecutorID))
}

func validJobResult(r storeprotocol.Result) bool {
	return !(r.Cancelled && r.TimedOut) && r.ExitCode >= 0 && r.ExitCode <= 255 && (r.LogsRef == "" || validID.MatchString(r.LogsRef))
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
	delete(j.dispatchSlots, executorID)
	changes := j.retireOffers(&next, prior)
	if err := j.publish(next, changes...); err != nil {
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
	changes := j.retireOffers(&next, session)
	return j.publish(next, changes...)
}

// Expire only moves unresolved claims to unknown. It never makes a job
// runnable again and does not trust clocks supplied by clients.
func (j *JSON) Expire(ctx context.Context) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return 0, err
	}
	var changes []event.Event
	now := j.now()
	next := j.state
	for _, ids := range j.active {
		for id := range ids {
			job := j.state.Jobs[id]
			if job.State == storeprotocol.Pending && (expiredAccess(j.state, job.Spec.Authorization, now) || j.signatureExpired(id, now)) {
				changes = cancelQueued(&next, job, changes)
				continue
			}
			if (job.State == storeprotocol.Claimed || job.State == storeprotocol.Accepted) && deadlinePassed(job, now) {
				if len(changes) == 0 {
					next.Jobs = cloneMap(j.state.Jobs)
				}
				job.State = storeprotocol.ResultUnknown
				next.Jobs[job.Spec.ID] = job
				changes = append(changes, jobChange(job, event.JobStateChanged))
			}
		}
	}
	if len(changes) == 0 {
		return 0, nil
	}
	if err := j.publish(next, changes...); err != nil {
		return 0, err
	}
	count := 0
	for _, change := range changes {
		if change.Type == event.JobStateChanged {
			count++
		}
	}
	return count, nil
}

func deadlinePassed(job storeprotocol.Job, now time.Time) bool {
	return job.Deadline.IsZero() || !now.Before(job.Deadline)
}

// retireOffers makes all unresolved offers from a fenced connection explicitly
// uncertain, in the same state transition that removes its access.
func (j *JSON) retireOffers(s *snapshot, prior storeprotocol.Session) []event.Event {
	var changes []event.Event
	if prior.Epoch == 0 {
		return nil
	}
	for id := range j.active[prior.ExecutorID] {
		job := s.Jobs[id]
		if job.IssuedTo == prior && (job.State == storeprotocol.Claimed || job.State == storeprotocol.Accepted) {
			if len(changes) == 0 {
				s.Jobs = cloneMap(s.Jobs)
			}
			job.State = storeprotocol.ResultUnknown
			s.Jobs[job.Spec.ID] = job
			changes = append(changes, jobChange(job, event.JobStateChanged))
		}
	}
	return changes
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
	if result.Cancelled && !job.CancelRequested {
		return job, storeprotocol.ErrConflict
	}
	// Timing is advisory and must never change result idempotency.
	executorTrace := result.Trace
	result.Trace = centerprotocol.ExecutorTrace{}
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
	if !job.ClaimedAt.IsZero() {
		elapsed := max(0, j.now().Sub(job.ClaimedAt))
		switch state {
		case storeprotocol.Accepted:
			job.Trace.Ack = elapsed
		case storeprotocol.Finished:
			job.Trace.Finish = elapsed
			job.Trace.Executor = executorTrace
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
	next := j.state
	next.Jobs = cloneMap(next.Jobs)
	next.Jobs[job.Spec.ID] = job
	changes := []event.Event{jobChange(job, event.JobStateChanged)}
	if job.CancelRequested && !j.state.Jobs[job.Spec.ID].CancelRequested {
		changes = append(changes, jobChange(job, event.JobCancelRequested))
	}
	if err := j.publish(next, changes...); err != nil {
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
