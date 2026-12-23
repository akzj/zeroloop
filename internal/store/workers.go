package store

import (
	"context"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

var _ storeprotocol.Workers = (*JSON)(nil)

func (j *JSON) RegisterWorker(ctx context.Context, id string, keyHash [32]byte) (storeprotocol.Worker, error) {
	if !validID.MatchString(id) || keyHash == ([32]byte{}) {
		return storeprotocol.Worker{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Worker{}, err
	}
	if _, exists := j.state.Workers[id]; exists {
		return storeprotocol.Worker{}, storeprotocol.ErrConflict
	}
	if _, exists := j.state.Executors[id]; exists {
		return storeprotocol.Worker{}, storeprotocol.ErrConflict
	}
	w := storeprotocol.Worker{ID: id, State: storeprotocol.WorkerActive}
	next := j.state
	next.Workers = cloneWorkers(next.Workers)
	next.WorkerKeys = cloneWorkerKeys(next.WorkerKeys)
	next.Workers[id] = w
	next.WorkerKeys[id] = keyHash
	if err := j.publish(next); err != nil {
		return storeprotocol.Worker{}, err
	}
	return w, nil
}

func (j *JSON) RevokeWorker(ctx context.Context, id string) (storeprotocol.Worker, error) {
	if !validID.MatchString(id) {
		return storeprotocol.Worker{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Worker{}, err
	}
	if j.state.AuthorityKeys[id] != ([32]byte{}) {
		return storeprotocol.Worker{}, storeprotocol.ErrFenced
	}
	w, ok := j.state.Workers[id]
	if !ok {
		return storeprotocol.Worker{}, storeprotocol.ErrNotFound
	}
	if w.State == storeprotocol.WorkerRevoked {
		return w, nil
	}
	w.State = storeprotocol.WorkerRevoked
	next := j.state
	next.Workers = cloneWorkers(next.Workers)
	next.Workers[id] = w
	if err := j.publish(next); err != nil {
		return storeprotocol.Worker{}, err
	}
	return w, nil
}

func (j *JSON) LookupWorker(ctx context.Context, id string) (storeprotocol.Worker, error) {
	if !validID.MatchString(id) {
		return storeprotocol.Worker{}, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return storeprotocol.Worker{}, err
	}
	w, ok := j.state.Workers[id]
	if !ok {
		return storeprotocol.Worker{}, storeprotocol.ErrNotFound
	}
	return w, nil
}

func cloneWorkers(in map[string]storeprotocol.Worker) map[string]storeprotocol.Worker {
	out := make(map[string]storeprotocol.Worker, len(in)+1)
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
		if id != w.ID || !validID.MatchString(id) || (w.State != storeprotocol.WorkerActive && w.State != storeprotocol.WorkerRevoked) {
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
		return centeridentity.Binding{Node: node, PublicKeyHash: key, Enabled: ok && j.state.Executors[node.ID].State == storeprotocol.Active}, nil
	case centeridentity.Worker:
		key, ok := j.state.WorkerKeys[node.ID]
		return centeridentity.Binding{Node: node, PublicKeyHash: key, Enabled: ok && j.state.Workers[node.ID].State == storeprotocol.WorkerActive}, nil
	default:
		return centeridentity.Binding{Node: node}, nil
	}
}
