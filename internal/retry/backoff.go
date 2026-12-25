// Package retry provides bounded jitter for reconnecting long-lived clients.
package retry

import (
	"context"
	"math/rand/v2"
	"time"
)

// Backoff is owned by a single loop. A healthy interval resets the delay.
type Backoff struct{ ceiling time.Duration }

func (b *Backoff) Reset() { b.ceiling = 0 }

func (b *Backoff) Wait(ctx context.Context) error {
	b.ceiling = min(max(time.Second, b.ceiling*2), 10*time.Second)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(b.ceiling/2 + rand.N(b.ceiling/2)):
		return nil
	}
}
