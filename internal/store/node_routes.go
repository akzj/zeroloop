package store

import (
	"bytes"
	"context"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// NodeRoutes exports the Enrollment registry's routing fields from one snapshot.
func (j *JSON) NodeRoutes(ctx context.Context) (centeridentity.RouteSnapshot, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return centeridentity.RouteSnapshot{}, err
	}
	revision := uint64(len(j.state.Audit) + len(j.state.Workers) + len(j.state.WorkerSignKeys))
	nodes := make([]centeridentity.NodeRoute, 0, len(j.state.Workers)+len(j.state.Executors))
	for id, worker := range j.state.Workers {
		state := centeridentity.RouteActive
		if worker.State == storeprotocol.WorkerRevoked {
			state = centeridentity.RouteRevoked
			revision++
		}
		pin := j.state.WorkerKeys[id]
		nodes = append(nodes, centeridentity.NodeRoute{
			Role: centeridentity.Worker, ID: id, State: state,
			WorkerTLSHash: pin[:], WorkerSignKey: bytes.Clone(j.state.WorkerSignKeys[id]),
		})
	}
	for id, executor := range j.state.Executors {
		var state centeridentity.NodeRouteState
		switch executor.State {
		case storeprotocol.Active:
			if _, bound := j.state.NodeKeys[id]; !bound {
				continue
			}
			state = centeridentity.RouteActive
		case storeprotocol.Revoked:
			state = centeridentity.RouteRevoked
		case storeprotocol.Deregistered:
			state = centeridentity.RouteDeregistered
		}
		nodes = append(nodes, centeridentity.NodeRoute{
			Role: centeridentity.Executor, ID: id, State: state, ExecutorName: executor.Name,
		})
	}
	return centeridentity.RouteSnapshot{Revision: revision, Nodes: nodes}, nil
}
