package centerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centersecret"
)

const snapshotVersion = 1

var (
	validName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	validID   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)
)

type snapshot struct {
	RouteRevision  *uint64                          `json:"route_revision,omitempty"`
	RouteDigest    string                           `json:"route_digest,omitempty"`
	RouteIDs       map[string]bool                  `json:"route_ids,omitempty"`
	Version        int                              `json:"version"`
	Executors      map[string]Executor              `json:"executors"`
	Audit          []AuditEvent                     `json:"audit"`
	Sessions       map[string]Session               `json:"sessions,omitempty"`
	Jobs           map[string]Job                   `json:"jobs,omitempty"`
	Invitations    map[string]Invitation            `json:"invitations,omitempty"`
	NodeKeys       map[string][32]byte              `json:"node_keys,omitempty"`
	Policy         Policy                           `json:"policy,omitzero"`
	Workers        map[string]Worker                `json:"workers,omitempty"`
	WorkerKeys     map[string][32]byte              `json:"worker_keys,omitempty"`
	WorkerSignKeys map[string][]byte                `json:"worker_sign_keys,omitempty"`
	WorkerInvites  map[string]WorkerInvitation      `json:"worker_invites,omitempty"`
	Envelopes      map[string]json.RawMessage       `json:"envelopes,omitempty"`
	Sealed         map[string]centersecret.Envelope `json:"sealed,omitempty"`
}

// JSON is a development Registry with exactly one owning instance per file.
// Concurrent calls to one instance are supported; cross-process sharing of the
// file is not. Use a dedicated, private state directory on a local filesystem.
// It is neither an HA store nor an independently retained audit log.
type JSON struct {
	mu       sync.Mutex
	path     string
	state    snapshot
	poisoned bool
	now      func() time.Time
}

var _ Registry = (*JSON)(nil)

func OpenJSON(path string) (*JSON, error) {
	if path == "" {
		return nil, ErrInvalid
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	j := &JSON{path: abs, now: time.Now, state: snapshot{Version: snapshotVersion, Executors: map[string]Executor{}}}
	if err := j.prepareChat(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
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
	return j, nil
}

// Replay the bounded development history to verify snapshot invariants and
// reject damage rather than treating it as an empty registry.
func (s snapshot) valid() bool {
	if s.Version != snapshotVersion || s.Executors == nil {
		return false
	}
	replayed := map[string]Executor{}
	names := map[string]bool{}
	for i, event := range s.Audit {
		if event.Sequence != uint64(i+1) || event.At.IsZero() || !validID.MatchString(event.ActorID) {
			return false
		}
		final, exists := s.Executors[event.ExecutorID]
		if !exists || final.ID != event.ExecutorID || !validID.MatchString(final.ID) || !validName.MatchString(final.Name) {
			return false
		}
		node := replayed[event.ExecutorID]
		switch event.Action {
		case Registered:
			if node.ID != "" || names[final.Name] {
				return false
			}
			node = Executor{ID: final.ID, Name: final.Name, State: Active}
			names[node.Name] = true
		case AccessRevoked:
			if node.State != Active {
				return false
			}
			node.State = Revoked
		case RegistrationGone:
			if node.State != Active && node.State != Revoked {
				return false
			}
			node.State = Deregistered
			delete(names, node.Name)
		default:
			return false
		}
		replayed[event.ExecutorID] = node
	}
	return maps.Equal(s.Executors, replayed) && s.validDispatch() && s.validEnrollment() && s.Policy.valid() && s.validWorkers() && s.validEnvelopes() && s.validSealed()
}

func (j *JSON) check(ctx context.Context) error {
	if j.poisoned {
		return ErrUnavailable
	}
	return ctx.Err()
}

func (j *JSON) RegisterExecutor(ctx context.Context, actorID, id, name string) (Executor, error) {
	if !validID.MatchString(actorID) || !validID.MatchString(id) || !validName.MatchString(name) {
		return Executor{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Executor{}, err
	}
	if _, exists := j.state.Executors[id]; exists {
		return Executor{}, ErrConflict
	}
	if _, exists := j.byName(name); exists || j.reserved(id, name, j.now()) {
		return Executor{}, ErrConflict
	}
	return j.commit(Executor{ID: id, Name: name, State: Active}, actorID, Registered)
}

func (j *JSON) RevokeExecutor(ctx context.Context, actorID, id string) (Executor, error) {
	return j.transition(ctx, actorID, id, Revoked, AccessRevoked)
}

func (j *JSON) DeregisterExecutor(ctx context.Context, actorID, id string) (Executor, error) {
	return j.transition(ctx, actorID, id, Deregistered, RegistrationGone)
}

func (j *JSON) transition(ctx context.Context, actorID, id string, state ExecutorState, action AuditAction) (Executor, error) {
	if !validID.MatchString(actorID) || !validID.MatchString(id) {
		return Executor{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Executor{}, err
	}
	if j.state.RouteIDs[id] {
		return Executor{}, ErrFenced
	}
	node, exists := j.state.Executors[id]
	if !exists {
		return Executor{}, ErrNotFound
	}
	if node.State == state {
		return node, nil
	}
	if node.State == Deregistered {
		return Executor{}, ErrConflict
	}
	node.State = state
	return j.commit(node, actorID, action)
}

func recordNode(next snapshot, node Executor, actorID string, action AuditAction, now time.Time) snapshot {
	next.Executors = maps.Clone(next.Executors)
	next.Executors[node.ID] = node
	if node.State != Active {
		next.retireOffers(next.Sessions[node.ID])
	}
	next.Audit = append(append([]AuditEvent(nil), next.Audit...), AuditEvent{})
	next.Audit[len(next.Audit)-1] = AuditEvent{
		Sequence: uint64(len(next.Audit)), At: now.UTC(), ActorID: actorID,
		Action: action, ExecutorID: node.ID,
	}
	return next
}

// commit is called with mu held.
func (j *JSON) commit(node Executor, actorID string, action AuditAction) (Executor, error) {
	next := recordNode(j.state, node, actorID, action, j.now())
	if err := j.publish(next); err != nil {
		return Executor{}, err
	}
	return node, nil
}

func (j *JSON) publish(next snapshot) error {
	renamed, err := j.persist(next)
	if err != nil {
		// If rename succeeded but its durability is uncertain, do not serve
		// potentially stale authorization state. Recover by reopening.
		j.poisoned = renamed
		return fmt.Errorf("%w: persist center snapshot: %v", ErrUnavailable, err)
	}
	j.state = next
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

func (j *JSON) LookupExecutor(ctx context.Context, id string) (Executor, error) {
	if !validID.MatchString(id) {
		return Executor{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Executor{}, err
	}
	node, exists := j.state.Executors[id]
	if !exists {
		return Executor{}, ErrNotFound
	}
	return node, nil
}

func (j *JSON) ResolveExecutor(ctx context.Context, name string) (Executor, error) {
	if !validName.MatchString(name) {
		return Executor{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Executor{}, err
	}
	node, exists := j.byName(name)
	if !exists {
		return Executor{}, ErrNotFound
	}
	return node, nil
}

func (j *JSON) byName(name string) (Executor, bool) {
	for _, node := range j.state.Executors {
		if node.Name == name && node.State != Deregistered {
			return node, true
		}
	}
	return Executor{}, false
}

func (j *JSON) AuditAfter(ctx context.Context, cursor uint64, limit int) ([]AuditEvent, error) {
	if limit < 1 || limit > 1000 {
		return nil, ErrInvalid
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
	return append([]AuditEvent(nil), j.state.Audit[start:end]...), nil
}
