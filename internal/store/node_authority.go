package store

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"time"
	"unicode"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

var _ storeprotocol.NodeAuthority = (*JSON)(nil)

func validNodeActor(actor string) bool {
	if actor == "" || len(actor) > 255 {
		return false
	}
	for _, r := range actor {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (j *JSON) EnrollNode(ctx context.Context, q storeprotocol.EnrollNodeRequest) error {
	if !centeridentity.ValidNodeID(q.Node.ID) || !validNodeActor(q.Actor) || q.TLSHash == ([32]byte{}) {
		return storeprotocol.ErrInvalid
	}
	switch q.Node.Role {
	case centeridentity.Executor:
		if !validName.MatchString(q.Name) || len(q.WorkerSignKey) != 0 {
			return storeprotocol.ErrInvalid
		}
	case centeridentity.Worker:
		if q.Name != "" || len(q.WorkerSignKey) != ed25519.PublicKeySize {
			return storeprotocol.ErrInvalid
		}
	default:
		return storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	id := q.Node.ID
	if pin, ok := j.state.AuthorityKeys[id]; ok {
		if pin != q.TLSHash || !j.state.nodeActive(q.Node) {
			return storeprotocol.ErrFenced
		}
		if q.Node.Role == centeridentity.Executor && j.state.Executors[id].Name != q.Name ||
			q.Node.Role == centeridentity.Worker && !bytes.Equal(j.state.WorkerSignKeys[id], q.WorkerSignKey) {
			return storeprotocol.ErrConflict
		}
		return nil
	}
	if j.state.Executors[id].ID != "" || j.state.Workers[id].ID != "" {
		return storeprotocol.ErrConflict
	}
	next := j.state
	now := j.now()
	if q.Node.Role == centeridentity.Executor {
		if _, exists := j.byName(q.Name); exists {
			return storeprotocol.ErrConflict
		}
		node := storeprotocol.Executor{ID: id, Name: q.Name, State: storeprotocol.Active}
		next = recordNode(next, node, q.Actor, storeprotocol.Registered, now)
	} else {
		next.Workers = cloneWorkers(next.Workers)
		next.WorkerKeys = cloneWorkerKeys(next.WorkerKeys)
		next.WorkerSignKeys = cloneByteMap(next.WorkerSignKeys)
		next.Workers[id] = storeprotocol.Worker{ID: id, State: storeprotocol.WorkerActive}
		next.WorkerKeys[id] = q.TLSHash
		next.WorkerSignKeys[id] = bytes.Clone(q.WorkerSignKey)
	}
	next.AuthorityKeys = cloneMap(next.AuthorityKeys)
	next.AuthorityKeys[id] = q.TLSHash
	next.addNodeEvent(q.Node, centeridentity.RouteActive, q.Actor, now)
	return j.publish(next, nodeChange(q.Node))
}

func (j *JSON) RevokeNode(ctx context.Context, q storeprotocol.RevokeNodeRequest) error {
	if !centeridentity.ValidNodeID(q.Node.ID) || !validNodeActor(q.Actor) {
		return storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	var changes []event.Event
	id := q.Node.ID
	if _, ok := j.state.AuthorityKeys[id]; !ok {
		return storeprotocol.ErrNotFound
	}
	next := j.state
	switch q.Node.Role {
	case centeridentity.Executor:
		node := next.Executors[id]
		if node.ID == "" {
			return storeprotocol.ErrNotFound
		}
		if node.State != storeprotocol.Active {
			return nil
		}
		node.State = storeprotocol.Revoked
		next = recordNode(next, node, q.Actor, storeprotocol.AccessRevoked, j.now())
		changes = j.retireOffers(&next, next.Sessions[id])
	case centeridentity.Worker:
		node := next.Workers[id]
		if node.ID == "" {
			return storeprotocol.ErrNotFound
		}
		if node.State != storeprotocol.WorkerActive {
			return nil
		}
		node.State = storeprotocol.WorkerRevoked
		next.Workers = cloneMap(next.Workers)
		next.Workers[id] = node
	default:
		return storeprotocol.ErrInvalid
	}
	next.addNodeEvent(q.Node, centeridentity.RouteRevoked, q.Actor, j.now())
	return j.publish(next, append(changes, nodeChange(q.Node))...)
}

func nodeChange(n centeridentity.Node) event.Event {
	e := event.Event{Type: event.NodeStateChanged}
	if n.Role == centeridentity.Executor {
		e.ExecutorID = n.ID
	} else {
		e.WorkerID = n.ID
	}
	return e
}

func (j *JSON) Bindings(ctx context.Context, nodes []centeridentity.Node) ([]centeridentity.Binding, error) {
	if len(nodes) == 0 || len(nodes) > centeridentity.MaxBatch {
		return nil, storeprotocol.ErrInvalid
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	out := make([]centeridentity.Binding, len(nodes))
	for i, n := range nodes {
		if !centeridentity.ValidNodeID(n.ID) || (n.Role != centeridentity.Executor && n.Role != centeridentity.Worker) {
			return nil, storeprotocol.ErrInvalid
		}
		out[i] = j.state.binding(n)
	}
	return out, nil
}

func (j *JSON) AuthoritativeBinding(ctx context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centeridentity.Binding{}, err
	}
	return j.state.binding(node), nil
}

func (s snapshot) binding(node centeridentity.Node) centeridentity.Binding {
	pin, ok := s.AuthorityKeys[node.ID]
	return centeridentity.Binding{Node: node, PublicKeyHash: pin, Enabled: ok && s.nodeActive(node)}
}

func (s snapshot) nodeActive(node centeridentity.Node) bool {
	switch node.Role {
	case centeridentity.Executor:
		return s.Executors[node.ID].State == storeprotocol.Active
	case centeridentity.Worker:
		return s.Workers[node.ID].State == storeprotocol.WorkerActive
	default:
		return false
	}
}

func (s *snapshot) addNodeEvent(node centeridentity.Node, state centeridentity.NodeRouteState, actor string, at time.Time) {
	s.NodeEvents = append(append([]storeprotocol.NodeEvent(nil), s.NodeEvents...), storeprotocol.NodeEvent{Node: node, State: state, Actor: actor, At: at.UTC()})
}
