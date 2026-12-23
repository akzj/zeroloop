package store

import (
	"bytes"
	"context"
	"crypto/ed25519"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// ApplyNodeRoute advances a single Enrollment-owned route.
func (j *JSON) ApplyNodeRoute(ctx context.Context, q centeridentity.RouteChange) (struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	node := q.Node
	if q.Sequence == 0 || !centeridentity.ValidNodeID(node.ID) {
		return struct{}{}, storeprotocol.ErrInvalid
	}
	prior := j.state.RouteVersions[node.ID]
	if q.Sequence < prior {
		return struct{}{}, storeprotocol.ErrFenced
	}
	next := j.state
	equal, err := j.projectRoute(&next, node)
	if err != nil {
		return struct{}{}, err
	}
	if q.Sequence == prior {
		if !equal {
			return struct{}{}, storeprotocol.ErrConflict
		}
		return struct{}{}, nil
	}
	next.RouteVersions = cloneMap(next.RouteVersions)
	next.RouteVersions[node.ID] = q.Sequence
	return struct{}{}, j.publish(next)
}

func (j *JSON) projectRoute(s *snapshot, node centeridentity.NodeRoute) (bool, error) {
	switch node.Role {
	case centeridentity.Worker:
		if s.Executors[node.ID].ID != "" {
			return false, storeprotocol.ErrConflict
		}
		state := storeprotocol.WorkerActive
		switch node.State {
		case centeridentity.RouteActive:
		case centeridentity.RouteRevoked:
			state = storeprotocol.WorkerRevoked
		default:
			return false, storeprotocol.ErrInvalid
		}
		if len(node.WorkerTLSHash) != 32 || [32]byte(node.WorkerTLSHash) == ([32]byte{}) ||
			(len(node.WorkerSignKey) != 0 && len(node.WorkerSignKey) != ed25519.PublicKeySize) || node.ExecutorName != "" {
			return false, storeprotocol.ErrInvalid
		}
		pin := [32]byte(node.WorkerTLSHash)
		worker := storeprotocol.Worker{ID: node.ID, State: state}
		old := s.Workers[node.ID]
		if old.ID != "" && (s.WorkerKeys[node.ID] != pin ||
			(old.State == storeprotocol.WorkerRevoked && state == storeprotocol.WorkerActive)) {
			return false, storeprotocol.ErrConflict
		}
		sign := s.WorkerSignKeys[node.ID]
		if len(sign) != 0 && !bytes.Equal(sign, node.WorkerSignKey) {
			return false, storeprotocol.ErrConflict
		}
		if old == worker && bytes.Equal(sign, node.WorkerSignKey) {
			return true, nil
		}
		s.Workers = cloneWorkers(s.Workers)
		s.WorkerKeys = cloneWorkerKeys(s.WorkerKeys)
		s.Workers[node.ID], s.WorkerKeys[node.ID] = worker, pin
		if len(node.WorkerSignKey) != 0 {
			s.WorkerSignKeys = cloneByteMap(s.WorkerSignKeys)
			s.WorkerSignKeys[node.ID] = bytes.Clone(node.WorkerSignKey)
		}
		return false, nil
	case centeridentity.Executor:
		return j.projectExecutorRoute(s, node)
	default:
		return false, storeprotocol.ErrInvalid
	}
}

func (j *JSON) projectExecutorRoute(s *snapshot, node centeridentity.NodeRoute) (bool, error) {
	if s.Workers[node.ID].ID != "" {
		return false, storeprotocol.ErrConflict
	}
	state := storeprotocol.ExecutorState(node.State)
	if !validName.MatchString(node.ExecutorName) || len(node.WorkerTLSHash) != 0 || len(node.WorkerSignKey) != 0 ||
		(state != storeprotocol.Active && state != storeprotocol.Revoked && state != storeprotocol.Deregistered) {
		return false, storeprotocol.ErrInvalid
	}
	prior, found := s.Executors[node.ID]
	if found && (prior.Name != node.ExecutorName ||
		(prior.State == storeprotocol.Deregistered && state != storeprotocol.Deregistered) ||
		(prior.State == storeprotocol.Revoked && state == storeprotocol.Active)) {
		return false, storeprotocol.ErrConflict
	}
	if !found {
		if other, exists := j.byName(node.ExecutorName); exists && other.ID != node.ID {
			return false, storeprotocol.ErrConflict
		}
		prior = storeprotocol.Executor{ID: node.ID, Name: node.ExecutorName, State: storeprotocol.Active}
		*s = recordNode(*s, prior, "enrollment", storeprotocol.Registered, j.now())
	}
	if prior.State == state {
		return found, nil
	}
	action := storeprotocol.AccessRevoked
	if state == storeprotocol.Deregistered {
		action = storeprotocol.RegistrationGone
	}
	prior.State = state
	*s = recordNode(*s, prior, "enrollment", action, j.now())
	return false, nil
}
