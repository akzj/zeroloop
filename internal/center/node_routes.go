package center

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
)

func reconcileNodeRoutes(ctx context.Context, source centeridentity.NodeRouteSource, store *centerstoreunix.Client) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := syncNodeRoutes(ctx, source, store); err != nil && ctx.Err() == nil {
			log.Printf("sync Enrollment node routes: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func syncNodeRoutes(ctx context.Context, source centeridentity.NodeRouteSource, store *centerstoreunix.Client) error {
	nodes, err := source.NodeRoutes(ctx)
	if err != nil {
		return err
	}
	var failures error
	// Apply removals first so a deregistered Executor can release its name.
	for _, active := range []bool{false, true} {
		for _, node := range nodes {
			if err := ctx.Err(); err != nil {
				return err
			}
			if (node.State == centeridentity.RouteActive) != active {
				continue
			}
			if err := syncNodeRoute(ctx, store, node); err != nil {
				failures = errors.Join(failures, fmt.Errorf("%s/%s: %w", node.Role, node.ID, err))
			}
		}
	}
	return failures
}

func syncNodeRoute(ctx context.Context, store *centerstoreunix.Client, node centeridentity.NodeRoute) error {
	const actor = "enrollment"
	switch node.Role {
	case centeridentity.Worker:
		switch node.State {
		case centeridentity.RouteActive:
			if len(node.WorkerTLSHash) != 32 || (len(node.WorkerSignKey) != 0 && len(node.WorkerSignKey) != 32) {
				return centerstore.ErrInvalid
			}
			pin := [32]byte(node.WorkerTLSHash)
			binding, err := store.Binding(ctx, centeridentity.Node{Role: centeridentity.Worker, ID: node.ID})
			if err != nil {
				return err
			}
			if !binding.Enabled {
				if _, err := store.RegisterWorker(ctx, node.ID, pin); err != nil {
					return err
				}
			} else if binding.PublicKeyHash != pin {
				return centerstore.ErrConflict
			}
			if len(node.WorkerSignKey) != 0 {
				return store.BindWorkerSignKey(ctx, node.ID, node.WorkerSignKey)
			}
			return nil
		case centeridentity.RouteRevoked:
			_, err := store.RevokeWorker(ctx, node.ID)
			if errors.Is(err, centerstore.ErrNotFound) {
				return nil
			}
			return err
		}
	case centeridentity.Executor:
		switch node.State {
		case centeridentity.RouteActive:
			current, err := store.LookupExecutor(ctx, node.ID)
			if errors.Is(err, centerstore.ErrNotFound) {
				_, err = store.RegisterExecutor(ctx, actor, node.ID, node.ExecutorName)
				return err
			}
			if err != nil {
				return err
			}
			if current.State != centerstore.Active || current.Name != node.ExecutorName {
				return centerstore.ErrConflict
			}
			return nil
		case centeridentity.RouteRevoked, centeridentity.RouteDeregistered:
			current, err := store.LookupExecutor(ctx, node.ID)
			if errors.Is(err, centerstore.ErrNotFound) {
				return nil
			}
			if err != nil || current.State == centerstore.Deregistered {
				return err
			}
			if node.State == centeridentity.RouteDeregistered {
				_, err = store.DeregisterExecutor(ctx, actor, node.ID)
			} else {
				_, err = store.RevokeExecutor(ctx, actor, node.ID)
			}
			return err
		}
	}
	return centerstore.ErrInvalid
}
