package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

const snapshotVersion = 2

var (
	validName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	validID   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)
)

type snapshot struct {
	LLMProfiles      map[string]map[string]storeprotocol.StoredProfile `json:"llm_profiles,omitempty"`
	UserEmails       map[string]string                                 `json:"user_emails,omitempty"`
	ExecutorProfiles map[string]storeprotocol.ExecutorProfile          `json:"executor_profiles,omitempty"`
	AccessExpiry     map[string]time.Time                              `json:"agent_executor_expiry,omitempty"`
	AuthorityKeys    map[string][32]byte                               `json:"authority_keys,omitempty"`
	NodeEvents       []storeprotocol.NodeEvent                         `json:"node_events,omitempty"`
	Version          int                                               `json:"version"`
	Executors        map[string]storeprotocol.Executor                 `json:"executors"`
	Audit            []storeprotocol.AuditEvent                        `json:"audit"`
	Sessions         map[string]storeprotocol.Session                  `json:"sessions,omitempty"`
	Jobs             map[string]storeprotocol.Job                      `json:"jobs,omitempty"`
	Invitations      map[string]Invitation                             `json:"invitations,omitempty"`
	NodeKeys         map[string][32]byte                               `json:"node_keys,omitempty"`
	AgentAccess      map[string]bool                                   `json:"agent_executor_settings,omitempty"`
	Policy           Policy                                            `json:"policy,omitzero"`
	Workers          map[string]storeprotocol.Worker                   `json:"workers,omitempty"`
	WorkerKeys       map[string][32]byte                               `json:"worker_keys,omitempty"`
	WorkerSignKeys   map[string][]byte                                 `json:"worker_sign_keys,omitempty"`
	WorkerInvites    map[string]WorkerInvitation                       `json:"worker_invites,omitempty"`
	Envelopes        map[string]json.RawMessage                        `json:"envelopes,omitempty"`
	Sealed           map[string]centersecret.Envelope                  `json:"sealed,omitempty"`
}

// JSON is a development Registry with exactly one owning instance per file.
// Concurrent calls to one instance are supported; cross-process sharing of the
// file is not. Use a dedicated, private state directory on a local filesystem.
// It is neither an HA store nor an independently retained audit log.
type JSON struct {
	dispatchSlots map[string]int
	runs          map[runKey]storeprotocol.Totals
	daily         map[dayKey]storeprotocol.Totals
	usage         map[usageKey]storeprotocol.Totals
	mu            sync.Mutex
	path          string
	state         snapshot
	poisoned      bool
	now           func() time.Time
	events        event.Publisher
	unresolved    map[storeprotocol.JobScope]map[string]struct{} // owner, Workspace and Agent -> active or uncertain jobs
	active        map[string]map[string]struct{}                 // executor -> unfinished jobs, under mu
}

var _ storeprotocol.Registry = (*JSON)(nil)

func OpenJSON(path string) (*JSON, error) { return OpenJSONWithEvents(path, nil) }

func OpenJSONWithEvents(path string, events event.Publisher) (*JSON, error) {
	if path == "" {
		return nil, storeprotocol.ErrInvalid
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	j := &JSON{events: events, path: abs, now: time.Now, state: snapshot{Version: snapshotVersion, Executors: map[string]storeprotocol.Executor{}}}
	if err := j.prepareChat(); err != nil {
		return nil, err
	}
	if err := j.openUsage(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
		j.rebuildActive()
		return j, nil
	}
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var s snapshot
	if err := d.Decode(&s); err != nil {
		return nil, fmt.Errorf("decode registry snapshot: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF || !s.valid() {
		return nil, errors.New("invalid registry snapshot")
	}
	j.state = s
	j.rebuildActive()
	if err := j.retireRegisteredTasks(); err != nil {
		return nil, err
	}
	return j, nil
}

// Replay the bounded development history to verify snapshot invariants and
// reject damage rather than treating it as an empty registry.
func (s snapshot) valid() bool {
	if s.Version != snapshotVersion || s.Executors == nil {
		return false
	}
	for id, key := range s.AuthorityKeys {
		executor, worker := s.Executors[id], s.Workers[id]
		if key == ([32]byte{}) || (executor.ID == "") == (worker.ID == "") ||
			(worker.ID != "" && s.WorkerKeys[id] != key) {
			return false
		}
	}
	replayed := map[string]storeprotocol.Executor{}
	names := map[string]bool{}
	for i, event := range s.Audit {
		validActor := validID.MatchString(event.ActorID)
		if _, authoritative := s.AuthorityKeys[event.ExecutorID]; authoritative {
			validActor = validNodeActor(event.ActorID)
		}
		if event.Sequence != uint64(i+1) || event.At.IsZero() || !validActor {
			return false
		}
		final, exists := s.Executors[event.ExecutorID]
		if !exists || final.ID != event.ExecutorID || !validID.MatchString(final.ID) || !validName.MatchString(final.Name) {
			return false
		}
		node := replayed[event.ExecutorID]
		switch event.Action {
		case storeprotocol.Registered:
			if node.ID != "" || names[final.Name] {
				return false
			}
			node = storeprotocol.Executor{ID: final.ID, Name: final.Name, State: storeprotocol.Active}
			names[node.Name] = true
		case storeprotocol.AccessRevoked:
			if node.State != storeprotocol.Active {
				return false
			}
			node.State = storeprotocol.Revoked
		case storeprotocol.RegistrationGone:
			if node.State != storeprotocol.Active && node.State != storeprotocol.Revoked {
				return false
			}
			node.State = storeprotocol.Deregistered
			delete(names, node.Name)
		default:
			return false
		}
		replayed[event.ExecutorID] = node
	}
	return maps.Equal(s.Executors, replayed) && s.validDispatch() && s.validEnrollment() && s.Policy.valid() && s.validWorkers() && s.validEnvelopes() && s.validSealed()
}

func (j *JSON) Ready(ctx context.Context) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.check(ctx)
}

func (j *JSON) check(ctx context.Context) error {
	if j.poisoned {
		return storeprotocol.ErrUnavailable
	}
	return ctx.Err()
}

func (j *JSON) RegisterExecutor(ctx context.Context, actorID, id, name string) (storeprotocol.Executor, error) {
	if !validID.MatchString(actorID) || !validID.MatchString(id) || !validName.MatchString(name) {
		return storeprotocol.Executor{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Executor{}, err
	}
	if _, exists := j.state.Executors[id]; exists {
		return storeprotocol.Executor{}, storeprotocol.ErrConflict
	}
	if _, exists := j.byName(name); exists || j.reserved(id, name, j.now()) {
		return storeprotocol.Executor{}, storeprotocol.ErrConflict
	}
	return j.commit(storeprotocol.Executor{ID: id, Name: name, State: storeprotocol.Active}, actorID, storeprotocol.Registered)
}

func (j *JSON) RevokeExecutor(ctx context.Context, actorID, id string) (storeprotocol.Executor, error) {
	return j.transition(ctx, actorID, id, storeprotocol.Revoked, storeprotocol.AccessRevoked)
}

func (j *JSON) DeregisterExecutor(ctx context.Context, actorID, id string) (storeprotocol.Executor, error) {
	return j.transition(ctx, actorID, id, storeprotocol.Deregistered, storeprotocol.RegistrationGone)
}

func (j *JSON) transition(ctx context.Context, actorID, id string, state storeprotocol.ExecutorState, action storeprotocol.AuditAction) (storeprotocol.Executor, error) {
	if !validID.MatchString(actorID) || !validID.MatchString(id) {
		return storeprotocol.Executor{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Executor{}, err
	}
	if j.state.AuthorityKeys[id] != ([32]byte{}) {
		return storeprotocol.Executor{}, storeprotocol.ErrFenced
	}
	node, exists := j.state.Executors[id]
	if !exists {
		return storeprotocol.Executor{}, storeprotocol.ErrNotFound
	}
	if node.State == state {
		return node, nil
	}
	if node.State == storeprotocol.Deregistered {
		return storeprotocol.Executor{}, storeprotocol.ErrConflict
	}
	node.State = state
	return j.commit(node, actorID, action)
}

func recordNode(next snapshot, node storeprotocol.Executor, actorID string, action storeprotocol.AuditAction, now time.Time) snapshot {
	next.Executors = maps.Clone(next.Executors)
	next.Executors[node.ID] = node
	next.Audit = append(append([]storeprotocol.AuditEvent(nil), next.Audit...), storeprotocol.AuditEvent{})
	next.Audit[len(next.Audit)-1] = storeprotocol.AuditEvent{
		Sequence: uint64(len(next.Audit)), At: now.UTC(), ActorID: actorID,
		Action: action, ExecutorID: node.ID,
	}
	return next
}

func (j *JSON) emit(e event.Event) {
	if j.events != nil {
		j.events.Publish(e)
	}
}

func jobChange(job storeprotocol.Job, kind event.Type) event.Event {
	a := job.Spec.Authorization
	return event.Event{Type: kind, WorkspaceID: a.WorkspaceID, AgentID: a.AgentID, ExecutorID: job.Spec.ExecutorID, JobID: job.Spec.ID}
}

// commit is called with mu held.
func (j *JSON) commit(node storeprotocol.Executor, actorID string, action storeprotocol.AuditAction) (storeprotocol.Executor, error) {
	next := recordNode(j.state, node, actorID, action, j.now())
	var changes []event.Event
	if node.State != storeprotocol.Active {
		changes = j.retireOffers(&next, next.Sessions[node.ID])
	}
	if err := j.publish(next, changes...); err != nil {
		return storeprotocol.Executor{}, err
	}
	return node, nil
}

func (j *JSON) publish(next snapshot, changes ...event.Event) error {
	// Mark before commit. Recovery always checks the committed job state.
	for _, change := range changes {
		if change.Type != event.JobStateChanged {
			continue
		}
		job := next.Jobs[change.JobID]
		if !hasJobNotice(job) {
			continue
		}
		if err := j.prepareJobNotice(job); err != nil {
			return fmt.Errorf("%w: prepare job notice: %v", storeprotocol.ErrUnavailable, err)
		}
		changes = append(changes, inboxAvailable(job.Spec.Authorization.WorkspaceID, job.Spec.WorkerID))
	}
	renamed, err := j.persist(next)
	if err != nil {
		// If rename succeeded but its durability is uncertain, do not serve
		// potentially stale authorization state. Recover by reopening.
		j.poisoned = renamed
		return fmt.Errorf("%w: persist center snapshot: %v", storeprotocol.ErrUnavailable, err)
	}
	j.state = next
	for _, change := range changes {
		if change.Type == event.JobStateChanged {
			job := next.Jobs[change.JobID]
			j.indexJob(job)
			if job.State == storeprotocol.ResultUnknown {
				slog.Warn("job.result_unknown", "job_id", change.JobID, "dispatch_id", job.DispatchID, "cancel_requested", job.CancelRequested, "deadline_passed", deadlinePassed(job, j.now()))
			} else if job.State == storeprotocol.Cancelled {
				slog.Info("job.cancelled", "job_id", change.JobID)
			}
		}
		if change.Type == event.JobCancelRequested {
			slog.Info("job.cancel_requested", "job_id", change.JobID)
		}
		j.emit(change)
	}
	return nil
}

func (j *JSON) persist(next snapshot) (renamed bool, err error) {
	dirPath := filepath.Dir(j.path)
	dir, err := os.Open(dirPath)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	tmp, err := os.CreateTemp(dirPath, ".registry-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(next)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), j.path); err != nil {
		return false, err
	}
	return true, dir.Sync()
}

func (j *JSON) LookupExecutor(ctx context.Context, id string) (storeprotocol.Executor, error) {
	if !validID.MatchString(id) {
		return storeprotocol.Executor{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Executor{}, err
	}
	node, exists := j.state.Executors[id]
	if !exists {
		return storeprotocol.Executor{}, storeprotocol.ErrNotFound
	}
	return node, nil
}

func (j *JSON) ResolveExecutor(ctx context.Context, name string) (storeprotocol.Executor, error) {
	if !validName.MatchString(name) {
		return storeprotocol.Executor{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Executor{}, err
	}
	node, exists := j.byName(name)
	if !exists {
		return storeprotocol.Executor{}, storeprotocol.ErrNotFound
	}
	return node, nil
}

func (j *JSON) byName(name string) (storeprotocol.Executor, bool) {
	for _, node := range j.state.Executors {
		if node.Name == name && node.State != storeprotocol.Deregistered {
			return node, true
		}
	}
	return storeprotocol.Executor{}, false
}

func (j *JSON) AuditAfter(ctx context.Context, cursor uint64, limit int) ([]storeprotocol.AuditEvent, error) {
	if limit < 1 || limit > 1000 {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	if cursor >= uint64(len(j.state.Audit)) {
		return nil, nil
	}
	start := int(cursor)
	end := start + min(limit, len(j.state.Audit)-start)
	return append([]storeprotocol.AuditEvent(nil), j.state.Audit[start:end]...), nil
}
