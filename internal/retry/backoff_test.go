package retry

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestBackoffBoundsResetAndCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Backoff
		for _, seconds := range []int{1, 2, 4, 8, 10, 10, 1} {
			if seconds == 1 {
				b.Reset()
			}
			start := time.Now()
			if err := b.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			limit := time.Duration(seconds) * time.Second
			if d := time.Since(start); d < limit/2 || d >= limit {
				t.Fatalf("delay %v ceiling %v", d, limit)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if b.Wait(ctx) != context.Canceled {
			t.Fatal("cancellation ignored")
		}
	})
}
