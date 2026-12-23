package center

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type nodeRouteSync struct {
	after   uint64
	pending map[string]centeridentity.RouteChange
}

func reconcileNodeRoutes(ctx context.Context, source centeridentity.NodeRouteSource, store *storeclient.Client) {
	var sync nodeRouteSync
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := sync.run(ctx, source, store); err != nil && ctx.Err() == nil {
			log.Printf("sync Enrollment node routes: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Store persists per-node versions, so a Center restart can replay from zero.
// Retry conflicting nodes independently of the feed cursor.
func (s *nodeRouteSync) run(ctx context.Context, source centeridentity.NodeRouteSource, store *storeclient.Client) error {
	if s.pending == nil {
		s.pending = make(map[string]centeridentity.RouteChange)
	}
	for range 16 {
		changes, err := source.NodeRouteChanges(ctx, s.after)
		if err != nil {
			return err
		}
		for _, change := range changes {
			if err := s.apply(ctx, store, change); err != nil {
				return err
			}
			s.after = change.Sequence
		}
		if len(changes) < centeridentity.RouteChangePageSize {
			break
		}
	}
	for _, change := range s.pending {
		if err := s.apply(ctx, store, change); err != nil {
			return err
		}
	}
	if len(s.pending) != 0 {
		for id := range s.pending {
			return fmt.Errorf("%d node routes rejected, including %q", len(s.pending), id)
		}
	}
	return nil
}

func (s *nodeRouteSync) apply(ctx context.Context, store *storeclient.Client, change centeridentity.RouteChange) error {
	id := change.Node.ID
	err := store.ApplyNodeRoute(ctx, change)
	switch {
	case err == nil, errors.Is(err, storeprotocol.ErrFenced):
		delete(s.pending, id)
	case errors.Is(err, storeprotocol.ErrConflict), errors.Is(err, storeprotocol.ErrInvalid):
		s.pending[id] = change
	default:
		return fmt.Errorf("project node %q: %w", id, err)
	}
	return nil
}
