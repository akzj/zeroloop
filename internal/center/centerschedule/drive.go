package centerschedule

import (
	"context"
	"time"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Sweep runs even with zero connected nodes. Multiple replicas may run it;
// only Store changes state. A caller supervises retries after backend errors.
func (s Scheduler) Sweep(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return storeprotocol.ErrInvalid
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		if _, err := s.Store.Expire(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}
