package centerschedule

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/akzj/zeroloop/internal/retry"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Sweep retries temporary Store failures independently of the listeners.
// Invalid configuration and authorization errors remain fatal.
func (s Scheduler) Sweep(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return storeprotocol.ErrInvalid
	}
	var backoff retry.Backoff
	down := false
	for {
		_, err := s.Store.Expire(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if !errors.Is(err, storeprotocol.ErrUnavailable) && !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if !down {
				slog.Warn("sweep.unavailable")
				down = true
			}
			if err := backoff.Wait(ctx); err != nil {
				return err
			}
			continue
		}
		if down {
			slog.Info("sweep.recovered")
			down = false
			backoff.Reset()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}
