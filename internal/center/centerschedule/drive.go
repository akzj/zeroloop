package centerschedule

import (
	"context"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Drive does an initial pull, pulls on matching hints, and keeps polling
// after hint loss or subscription closure. The caller owns connection lifetime
// and handles any returned Store error; never keep shipping on stale state.
func (c *Connection) Drive(ctx context.Context, interval time.Duration, hints <-chan centerprotocol.DispatchHint) error {
	if interval <= 0 {
		return storeprotocol.ErrInvalid
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		found, err := c.ReconcileOne(ctx)
		if err != nil {
			return err
		}
		if found {
			continue
		}
		waiting := true
		for waiting {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				waiting = false
			case hint, ok := <-hints:
				if !ok {
					hints = nil
				} else if hint.ExecutorID == c.session.ExecutorID {
					waiting = false
				}
			}
		}
	}
}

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
