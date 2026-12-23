package center

import (
	"context"
	"log"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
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
	snapshot, err := source.NodeRoutes(ctx)
	if err != nil {
		return err
	}
	return store.ApplyNodeRoutes(ctx, snapshot)
}
