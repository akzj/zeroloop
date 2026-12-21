package centerstore

import (
	"context"

	"github.com/akzj/zeroloop/internal/centeridentity"
)

type WorkerState string

const (
	WorkerActive  WorkerState = "active"
	WorkerRevoked WorkerState = "revoked"
)

// Worker is a fixture/admin-provisioned inference node. It is independent of
// Executor enrollment and Job dispatch.
type Worker struct {
	ID    string      `json:"id"`
	State WorkerState `json:"state"`
}

// Workers is the Store contract for Worker mTLS admission. Creation is trusted
// Unix/admin only (no invite redeem in this slice).
type Workers interface {
	RegisterWorker(ctx context.Context, id string, keyHash [32]byte) (Worker, error)
	RevokeWorker(ctx context.Context, id string) (Worker, error)
	LookupWorker(ctx context.Context, id string) (Worker, error)
}

var _ Workers = (*JSON)(nil)

func (j *JSON) RegisterWorker(ctx context.Context, id string, keyHash [32]byte) (Worker, error) {
	if !validID.MatchString(id) || keyHash == ([32]byte{}) {
		return Worker{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Worker{}, err
	}
	if _, exists := j.state.Workers[id]; exists {
		return Worker{}, ErrConflict
	}
	if _, exists := j.state.Executors[id]; exists {
		return Worker{}, ErrConflict
	}
	w := Worker{ID: id, State: WorkerActive}
	next := j.state
	next.Workers = cloneWorkers(next.Workers)
	next.WorkerKeys = cloneWorkerKeys(next.WorkerKeys)
	next.Workers[id] = w
	next.WorkerKeys[id] = keyHash
	if err := j.publish(next); err != nil {
		return Worker{}, err
	}
	return w, nil
}

func (j *JSON) RevokeWorker(ctx context.Context, id string) (Worker, error) {
	if !validID.MatchString(id) {
		return Worker{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Worker{}, err
	}
	w, ok := j.state.Workers[id]
	if !ok {
		return Worker{}, ErrNotFound
	}
	if w.State == WorkerRevoked {
		return w, nil
	}
	w.State = WorkerRevoked
	next := j.state
	next.Workers = cloneWorkers(next.Workers)
	next.Workers[id] = w
	if err := j.publish(next); err != nil {
		return Worker{}, err
	}
	return w, nil
}

func (j *JSON) LookupWorker(ctx context.Context, id string) (Worker, error) {
	if !validID.MatchString(id) {
		return Worker{}, ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return Worker{}, err
	}
	w, ok := j.state.Workers[id]
	if !ok {
		return Worker{}, ErrNotFound
	}
	return w, nil
}

func cloneWorkers(in map[string]Worker) map[string]Worker {
	out := make(map[string]Worker, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneWorkerKeys(in map[string][32]byte) map[string][32]byte {
	out := make(map[string][32]byte, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (s snapshot) validWorkers() bool {
	if len(s.Workers) != len(s.WorkerKeys) {
		return false
	}
	for id, w := range s.Workers {
		if id != w.ID || !validID.MatchString(id) || (w.State != WorkerActive && w.State != WorkerRevoked) {
			return false
		}
		key, ok := s.WorkerKeys[id]
		if !ok || key == ([32]byte{}) {
			return false
		}
		if _, exists := s.Executors[id]; exists {
			return false
		}
		if sign, ok := s.WorkerSignKeys[id]; ok && len(sign) != 32 {
			return false
		}
	}
	for id := range s.WorkerKeys {
		if _, ok := s.Workers[id]; !ok {
			return false
		}
	}
	for id := range s.WorkerSignKeys {
		if _, ok := s.Workers[id]; !ok {
			return false
		}
	}
	return s.validWorkerInvites()
}

// Binding admits Executor via enrollment NodeKeys, or Worker via WorkerKeys.
func (j *JSON) Binding(ctx context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centeridentity.Binding{}, err
	}
	switch node.Role {
	case centeridentity.Executor:
		key, ok := j.state.NodeKeys[node.ID]
		return centeridentity.Binding{Node: node, PublicKeyHash: key, Enabled: ok && j.state.Executors[node.ID].State == Active}, nil
	case centeridentity.Worker:
		key, ok := j.state.WorkerKeys[node.ID]
		return centeridentity.Binding{Node: node, PublicKeyHash: key, Enabled: ok && j.state.Workers[node.ID].State == WorkerActive}, nil
	default:
		return centeridentity.Binding{Node: node}, nil
	}
}
