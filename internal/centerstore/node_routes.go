package centerstore

import (
	"bytes"
	"context"

	"github.com/akzj/zeroloop/internal/centeridentity"
)

// NodeRoutes exports the Enrollment registry's routing fields from one snapshot.
func (j *JSON) NodeRoutes(ctx context.Context) ([]centeridentity.NodeRoute, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	nodes := make([]centeridentity.NodeRoute, 0, len(j.state.Workers)+len(j.state.Executors))
	for id, worker := range j.state.Workers {
		state := centeridentity.RouteActive
		if worker.State == WorkerRevoked {
			state = centeridentity.RouteRevoked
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
		case Active:
			if _, bound := j.state.NodeKeys[id]; !bound {
				continue
			}
			state = centeridentity.RouteActive
		case Revoked:
			state = centeridentity.RouteRevoked
		case Deregistered:
			state = centeridentity.RouteDeregistered
		}
		nodes = append(nodes, centeridentity.NodeRoute{
			Role: centeridentity.Executor, ID: id, State: state, ExecutorName: executor.Name,
		})
	}
	return nodes, nil
}
