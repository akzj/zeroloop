package keyservice

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

var (
	ErrDenied      = errors.New("key service denied")
	ErrUnavailable = errors.New("key service unavailable")
	ErrMissing     = errors.New("sealed job content unavailable")
)

var taskID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.-]{0,127}$`)

type WorkspaceAuthority interface {
	WorkspaceAccess(context.Context, string) (centerprotocol.WorkspaceAccess, error)
}

type Job struct {
	ID, Workspace, Agent, Executor string
	Worker                         string `json:",omitempty"`
	ContentRef, ContentHash        string `json:",omitempty"`
}

type Request struct {
	JobID, TicketID, Purpose string
	Recipient                []byte
}

type Ticket struct {
	ID                                  string
	Job                                 Job
	Purpose, Fingerprint, ObjectVersion string
	Status                              string
	ExpiresAt                           time.Time
	DecidedAt                           time.Time
	DecidedBy                           centerpolicy.Subject
}

type Release struct {
	SealedKey []byte
	Log       centersecret.Envelope
}

type record struct {
	Ticket
	Recipient []byte
	SealedKey []byte
}

type state struct {
	Jobs    map[string]Job
	Tickets map[string]record
}

type wrapper interface {
	Wrap(context.Context, string, []byte, []byte) ([]byte, error)
	Unwrap(context.Context, string, []byte, []byte) ([]byte, error)
}

type jobStore interface {
	ReadAgentJob(context.Context, storeprotocol.JobReadRequest) (storeprotocol.JobRead, error)
	Job(context.Context, string) (centerprotocol.Job, error)
	GetSealed(context.Context, string) (centersecret.Envelope, error)
}

type Service struct {
	previews          previewCache
	ImageKey          string
	ImageAuthority    ImageAuthority
	mu                sync.Mutex
	path, key         string
	workspaces        WorkspaceAuthority
	executors         map[string]bool
	state             state
	vault             wrapper
	store             jobStore
	now               func() time.Time
	EdgeKeys          map[string]*ecdh.PrivateKey
	Registry          centeridentity.Registry
	WorkspaceStateKey string
	WorkspaceRegistry centeridentity.Registry
}

func Open(path, key string, workspaces WorkspaceAuthority, executors map[string]bool, vault wrapper, store jobStore) (*Service, error) {
	s := &Service{path: path, key: key, workspaces: workspaces, executors: executors, vault: vault, store: store, now: time.Now}
	if err := jsonfile.Read(path, &s.state); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if s.state.Jobs == nil {
		s.state.Jobs = map[string]Job{}
	}
	if s.state.Tickets == nil {
		s.state.Tickets = map[string]record{}
	}
	return s, nil
}

// Node status is checked against Enrollment for every node operation.
func (s *Service) nodeEnabled(ctx context.Context, role centeridentity.Role, id string) bool {
	if !centeridentity.ValidNodeID(id) {
		return false
	}
	if s.Registry == nil {
		return role == centeridentity.Worker || s.executors[id]
	}
	node := centeridentity.Node{Role: role, ID: id}
	b, err := s.Registry.Binding(ctx, node)
	return err == nil && b.Node == node && b.Enabled
}

func (s *Service) Register(ctx context.Context, worker string, job Job) error {
	if len(s.EdgeKeys) != 0 || !taskID.MatchString(job.ContentRef) || len(job.ContentHash) != 64 {
		return ErrDenied
	}
	if _, err := hex.DecodeString(job.ContentHash); err != nil {
		return ErrDenied
	}
	return s.register(ctx, worker, job)
}

func (s *Service) register(ctx context.Context, worker string, job Job) error {
	if !s.nodeEnabled(ctx, centeridentity.Worker, worker) || !s.nodeEnabled(ctx, centeridentity.Executor, job.Executor) {
		return ErrDenied
	}
	if !taskID.MatchString(job.ID) || !taskID.MatchString(job.Workspace) || !taskID.MatchString(job.Agent) {
		return ErrDenied
	}
	if err := s.allowWorkspace(ctx, job.Workspace, worker, centerpolicy.Subject{}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	job.Worker = worker
	if old, exists := s.state.Jobs[job.ID]; exists {
		if old == job {
			return nil
		}
		return ErrDenied
	}
	s.state.Jobs[job.ID] = job
	if err := s.persist(); err != nil {
		delete(s.state.Jobs, job.ID)
		return err
	}
	return nil
}

func (s *Service) persist() error {
	if err := jsonfile.Write(s.path, s.state); err != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Service) job(id string) Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Jobs[id]
}

func (s *Service) accessJob(ctx context.Context, id string) (Job, error) {
	if len(s.EdgeKeys) != 0 && taskID.MatchString(id) {
		stored, err := s.store.Job(ctx, id)
		if err != nil && !errors.Is(err, storeprotocol.ErrNotFound) {
			return Job{}, ErrUnavailable
		}
		spec := stored.Spec
		if err == nil && spec.WorkerID != "" && spec.Authorization.Valid() {
			return Job{ID: spec.ID, Workspace: spec.Authorization.WorkspaceID, Agent: spec.Authorization.AgentID,
				Executor: spec.ExecutorID, Worker: spec.WorkerID, ContentRef: spec.ContentRef, ContentHash: spec.ContentHash}, nil
		}
	}
	if job := s.job(id); job.ID != "" {
		return job, nil
	}
	return Job{}, ErrDenied
}

func (s *Service) allowWorkspace(ctx context.Context, id, worker string, user centerpolicy.Subject) error {
	if id == "" || (worker == "" && (user.Issuer == "" || user.ID == "")) {
		return ErrDenied
	}
	if s.workspaces == nil {
		return ErrUnavailable
	}
	scope, err := s.workspaces.WorkspaceAccess(ctx, id)
	if errors.Is(err, storeprotocol.ErrNotFound) {
		return ErrDenied
	}
	if err != nil {
		return ErrUnavailable
	}
	if worker != "" && scope.WorkerID == worker || worker == "" && scope.Owner == user {
		return nil
	}
	return ErrDenied
}

type objectKind string

const (
	finalOutput    objectKind = "zeroloop-final-output-v1"
	taskInput      objectKind = "zeroloop-task-input-v1"
	outputSnapshot objectKind = "zeroloop-output-snapshot-v1"
)

// The Transit context binds the key to the job, purpose and exact ciphertext.
func binding(job Job, kind objectKind, ref string, env centersecret.Envelope) []byte {
	digest := sha256.Sum256(env.Ciphertext)
	fields := []any{kind, job, env.Nonce, digest}
	if ref != "" {
		fields = append(fields, ref)
	}
	raw, _ := json.Marshal(fields)
	sum := sha256.Sum256(raw)
	return sum[:]
}

func version(env centersecret.Envelope) string {
	raw, _ := json.Marshal(env)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func readableEnvelope(env centersecret.Envelope) bool {
	return env.Version == centersecret.EdgeVersion && env.Valid() || env.Version == 0 && centersecret.IsTransitWrap(env.WrappedKey)
}

func edgeScope(job Job, kind objectKind, ref string) centersecret.Scope {
	scope := centersecret.Scope{JobID: job.ID, Ref: ref}
	switch kind {
	case taskInput:
		scope.Purpose = centersecret.Input
	case outputSnapshot:
		scope.Purpose = centersecret.Snapshot
	case finalOutput:
		scope.Purpose = centersecret.FinalOutput
	}
	return scope
}

func (s *Service) sealed(ctx context.Context, id string) (centersecret.Envelope, error) {
	env, err := s.store.GetSealed(ctx, id+"-logs")
	if errors.Is(err, storeprotocol.ErrNotFound) || err == nil && !readableEnvelope(env) {
		return centersecret.Envelope{}, ErrMissing
	}
	if err != nil {
		return centersecret.Envelope{}, ErrUnavailable
	}
	return env, nil
}

func (s *Service) Seal(ctx context.Context, executor, id string, plain []byte) (centersecret.Envelope, error) {
	job := s.job(id)
	if job.ID == "" || job.Executor != executor || !s.nodeEnabled(ctx, centeridentity.Executor, executor) || len(plain) > centerprotocol.MaxJobOutput {
		return centersecret.Envelope{}, ErrDenied
	}
	if old, err := s.sealed(ctx, id); err == nil {
		actual, err := s.open(ctx, job, finalOutput, "", old)
		if err != nil {
			return centersecret.Envelope{}, err
		}
		if !bytes.Equal(actual, plain) {
			return centersecret.Envelope{}, ErrDenied
		}
		return old, nil
	} else if !errors.Is(err, ErrMissing) {
		return centersecret.Envelope{}, err
	}
	return s.seal(ctx, job, finalOutput, "", plain)
}

func (s *Service) SealInput(ctx context.Context, worker string, job Job, ref string, plain []byte) (centersecret.Envelope, error) {
	if !taskID.MatchString(ref) || len(plain) == 0 || len(plain) > centerprotocol.MaxShellBytes {
		return centersecret.Envelope{}, ErrDenied
	}
	if err := s.register(ctx, worker, job); err != nil {
		return centersecret.Envelope{}, err
	}
	return s.seal(ctx, s.job(job.ID), taskInput, ref, plain)
}

func (s *Service) OpenInput(ctx context.Context, executor, id, ref string, env centersecret.Envelope) ([]byte, error) {
	job := s.job(id)
	if job.ID == "" || job.Executor != executor || !s.nodeEnabled(ctx, centeridentity.Executor, executor) || !taskID.MatchString(ref) || len(env.Ciphertext) > centerprotocol.MaxShellBytes+16 {
		return nil, ErrDenied
	}
	return s.open(ctx, job, taskInput, ref, env)
}

func (s *Service) SealSnapshot(ctx context.Context, executor, id string, plain []byte) (centersecret.Envelope, error) {
	job := s.job(id)
	if job.ID == "" || job.Executor != executor || !s.nodeEnabled(ctx, centeridentity.Executor, executor) || len(plain) == 0 || len(plain) > centerprotocol.MaxJobOutput {
		return centersecret.Envelope{}, ErrDenied
	}
	return s.seal(ctx, job, outputSnapshot, "", plain)
}

// ReadInput resolves the committed input reference on the server and can only
// open objects bound by Transit to the independently registered job.
func (s *Service) ReadInput(ctx context.Context, user centerpolicy.Subject, scope Job) ([]byte, error) {
	job, err := s.accessJob(ctx, scope.ID)
	if err != nil {
		return nil, err
	}
	if job.Workspace != scope.Workspace || job.Agent != scope.Agent {
		return nil, ErrDenied
	}
	if err := s.allowWorkspace(ctx, job.Workspace, "", user); err != nil {
		return nil, err
	}
	stored, err := s.store.Job(ctx, job.ID)
	if errors.Is(err, storeprotocol.ErrNotFound) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	ownerScope := centerprotocol.JobScope{
		User: user, WorkspaceID: job.Workspace, AgentID: job.Agent, ExecutorID: job.Executor,
	}
	ref := stored.Spec.ContentRef
	if stored.Spec.ID != job.ID || !ownerScope.Owns(stored) || !taskID.MatchString(ref) || (job.ContentRef != "" && job.ContentRef != ref) {
		return nil, ErrDenied
	}
	env, err := s.store.GetSealed(ctx, ref)
	if errors.Is(err, storeprotocol.ErrNotFound) || (err == nil && !readableEnvelope(env)) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	if len(env.Ciphertext) > centerprotocol.MaxShellBytes+16 || (job.ContentHash != "" && job.ContentHash != version(env)) {
		return nil, ErrDenied
	}
	return s.open(ctx, job, taskInput, ref, env)
}

func (s *Service) OpenSnapshot(ctx context.Context, worker string, scope Job, env centersecret.Envelope) ([]byte, error) {
	job, err := s.accessJob(ctx, scope.ID)
	if err != nil {
		return nil, err
	}
	if job.Workspace != scope.Workspace || job.Agent != scope.Agent || job.Executor != scope.Executor ||
		!s.nodeEnabled(ctx, centeridentity.Worker, worker) || len(env.Ciphertext) > centerprotocol.MaxJobOutput+16 {
		return nil, ErrDenied
	}
	if err := s.allowWorkspace(ctx, job.Workspace, worker, centerpolicy.Subject{}); err != nil {
		return nil, err
	}
	return s.open(ctx, job, outputSnapshot, "", env)
}

func (s *Service) seal(ctx context.Context, job Job, kind objectKind, ref string, plain []byte) (centersecret.Envelope, error) {
	var key [32]byte
	rand.Read(key[:])
	defer clear(key[:])
	env, err := centersecret.Encrypt(key[:], plain)
	if err != nil {
		return centersecret.Envelope{}, err
	}
	env.WrappedKey, err = s.vault.Wrap(ctx, s.key, binding(job, kind, ref, env), key[:])
	return env, err
}

func (s *Service) open(ctx context.Context, job Job, kind objectKind, ref string, env centersecret.Envelope) ([]byte, error) {
	if env.Version == centersecret.EdgeVersion {
		plain, err := centersecret.OpenEdge(edgeScope(job, kind, ref), env, s.EdgeKeys)
		if err != nil {
			return nil, ErrDenied
		}
		return plain, nil
	}
	if env.Version != 0 {
		return nil, ErrDenied
	}
	key, err := s.vault.Unwrap(ctx, s.key, binding(job, kind, ref, env), env.WrappedKey)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return centersecret.Decrypt(key, env)
}

func (s *Service) Read(ctx context.Context, worker string, user centerpolicy.Subject, scope Job) ([]byte, error) {
	job, err := s.accessJob(ctx, scope.ID)
	if err != nil {
		return nil, err
	}
	if job.Workspace != scope.Workspace || job.Agent != scope.Agent ||
		worker != "" && (job.Executor != scope.Executor || !s.nodeEnabled(ctx, centeridentity.Worker, worker)) {
		return nil, ErrDenied
	}
	if err := s.allowWorkspace(ctx, job.Workspace, worker, user); err != nil {
		return nil, err
	}
	env, err := s.sealed(ctx, job.ID)
	if err != nil {
		return nil, err
	}
	return s.open(ctx, job, finalOutput, "", env)
}

func (s *Service) Submit(ctx context.Context, executor string, req Request) error {
	job, err := s.accessJob(ctx, req.JobID)
	if err != nil {
		return err
	}
	if executor != job.Executor || !s.nodeEnabled(ctx, centeridentity.Executor, executor) || !identifier.MatchString(req.TicketID) || len(req.Purpose) == 0 || len(req.Purpose) > 512 {
		return ErrDenied
	}
	pub, err := ecdh.X25519().NewPublicKey(req.Recipient)
	if err != nil || bytes.Equal(pub.Bytes(), make([]byte, 32)) {
		return ErrDenied
	}
	env, err := s.sealed(ctx, job.ID)
	if err != nil {
		return err
	}
	fp := sha256.Sum256(req.Recipient)
	row := record{Ticket: Ticket{ID: req.TicketID, Job: job, Purpose: req.Purpose, Fingerprint: hex.EncodeToString(fp[:]),
		ObjectVersion: version(env), Status: "pending", ExpiresAt: s.now().UTC().Add(15 * time.Minute)}, Recipient: bytes.Clone(req.Recipient)}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, exists := s.state.Tickets[req.TicketID]; exists {
		if old.Job == job && old.Purpose == row.Purpose && old.ObjectVersion == row.ObjectVersion && bytes.Equal(old.Recipient, row.Recipient) {
			return nil
		}
		return ErrDenied
	}
	s.state.Tickets[req.TicketID] = row
	if err := s.persist(); err != nil {
		delete(s.state.Tickets, req.TicketID)
		return err
	}
	return nil
}

func (s *Service) Pending(ctx context.Context, user centerpolicy.Subject) ([]Ticket, error) {
	s.mu.Lock()
	var pending []Ticket
	for _, r := range s.state.Tickets {
		if r.Status == "pending" && s.now().Before(r.ExpiresAt) {
			pending = append(pending, r.Ticket)
		}
	}
	s.mu.Unlock()
	out := []Ticket{}
	access := make(map[string]error)
	for _, ticket := range pending {
		workspace := ticket.Job.Workspace
		err, checked := access[workspace]
		if !checked {
			err = s.allowWorkspace(ctx, workspace, "", user)
			access[workspace] = err
		}
		if errors.Is(err, ErrDenied) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, ticket)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ExpiresAt.Before(out[j].ExpiresAt) })
	return out, nil
}

func (s *Service) Decide(ctx context.Context, user centerpolicy.Subject, id string, approve bool) error {
	s.mu.Lock()
	row := s.state.Tickets[id]
	s.mu.Unlock()
	if !s.nodeEnabled(ctx, centeridentity.Executor, row.Job.Executor) || !s.now().Before(row.ExpiresAt) {
		return ErrDenied
	}
	if err := s.allowWorkspace(ctx, row.Job.Workspace, "", user); err != nil {
		return err
	}
	status := "rejected"
	if approve {
		status = "released"
	}
	if row.Status == status && row.DecidedBy == user {
		return nil
	}
	if row.Status != "pending" {
		return ErrDenied
	}
	next := row
	if approve {
		env, err := s.sealed(ctx, row.Job.ID)
		if err != nil {
			return err
		}
		if version(env) != row.ObjectVersion {
			return ErrDenied
		}
		var dek []byte
		if env.Version == centersecret.EdgeVersion {
			dek, err = centersecret.UnwrapEdge(edgeScope(row.Job, finalOutput, ""), env, s.EdgeKeys)
			if err != nil {
				err = ErrDenied
			}
		} else {
			dek, err = s.vault.Unwrap(ctx, s.key, binding(row.Job, finalOutput, "", env), env.WrappedKey)
		}
		if err != nil {
			return err
		}
		defer clear(dek)
		pub, err := ecdh.X25519().NewPublicKey(row.Recipient)
		if err != nil {
			return ErrDenied
		}
		pk, err := hpke.NewDHKEMPublicKey(pub)
		if err != nil {
			return ErrDenied
		}
		next.SealedKey, err = hpke.Seal(pk, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), ReleaseInfo(row.Ticket), dek)
		if err != nil {
			return ErrDenied
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.state.Tickets[id]
	if current.Status == status && current.DecidedBy == user && s.now().Before(row.ExpiresAt) {
		return nil
	}
	if current.Status != "pending" || !s.now().Before(row.ExpiresAt) {
		return ErrDenied
	}
	next.Status, next.DecidedBy, next.DecidedAt = status, user, s.now().UTC()
	s.state.Tickets[id] = next
	if err := s.persist(); err != nil {
		s.state.Tickets[id] = row
		return err
	}
	return nil
}

func ReleaseInfo(ticket Ticket) []byte {
	raw, _ := json.Marshal([]string{"zeroloop-log-release-v1", ticket.ID, ticket.Job.ID, ticket.ObjectVersion})
	return raw
}

func (s *Service) Collect(ctx context.Context, executor, id string) (Ticket, Release, error) {
	s.mu.Lock()
	row := s.state.Tickets[id]
	s.mu.Unlock()
	if executor == "" || row.Job.Executor != executor || !s.nodeEnabled(ctx, centeridentity.Executor, executor) || row.Status != "released" || !s.now().Before(row.ExpiresAt) {
		return Ticket{}, Release{}, ErrDenied
	}
	if err := s.allowWorkspace(ctx, row.Job.Workspace, "", row.DecidedBy); err != nil {
		return Ticket{}, Release{}, err
	}
	env, err := s.sealed(ctx, row.Job.ID)
	if err != nil {
		return Ticket{}, Release{}, err
	}
	if version(env) != row.ObjectVersion || !s.now().Before(row.ExpiresAt) {
		return Ticket{}, Release{}, ErrDenied
	}
	env.WrappedKey = nil
	env.Recipients = nil
	return row.Ticket, Release{SealedKey: bytes.Clone(row.SealedKey), Log: env}, nil
}
