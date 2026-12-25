package rpc

import (
	"context"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// EnrollmentHandler is mounted only for Enrollment's service identity or its
// dedicated private socket.
func EnrollmentHandler(authority storeprotocol.NodeAuthority) http.Handler {
	m := http.NewServeMux()
	bind(m, "enroll-node", func(ctx context.Context, q storeprotocol.EnrollNodeRequest) (struct{}, error) {
		return struct{}{}, authority.EnrollNode(ctx, q)
	})
	bind(m, "revoke-node", func(ctx context.Context, q storeprotocol.RevokeNodeRequest) (struct{}, error) {
		return struct{}{}, authority.RevokeNode(ctx, q)
	})
	bind(m, "node-binding", authority.AuthoritativeBinding)
	return m
}

func workerDirectoryHandler(worker string, directory storeprotocol.WorkerDirectory) http.Handler {
	m := http.NewServeMux()
	bind(m, "worker-executors", func(ctx context.Context, q storeprotocol.ChatOrigin) ([]storeprotocol.AvailableExecutor, error) {
		if !centeridentity.ValidNodeID(worker) {
			return nil, storeprotocol.ErrFenced
		}
		return directory.WorkerExecutors(ctx, worker, q)
	})
	return m
}
