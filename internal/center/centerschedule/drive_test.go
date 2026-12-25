package centerschedule

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type sweepFixture struct {
	storeprotocol.Dispatch
	until time.Time
	calls int
}

func (f *sweepFixture) Expire(context.Context) (int, error) {
	f.calls++
	if time.Now().Before(f.until) {
		return 0, storeprotocol.ErrUnavailable
	}
	// Simulate a permanent failure on the next tick after recovery.
	if f.until.IsZero() {
		return 0, storeprotocol.ErrFenced
	}
	f.until = time.Time{}
	return 0, nil
}

func TestSweepRecovery(t *testing.T) {
	for _, d := range []time.Duration{5 * time.Second, 30 * time.Second, 120 * time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				f := &sweepFixture{until: start.Add(d)}
				err := (Scheduler{Store: f}).Sweep(t.Context(), time.Second)
				elapsed := time.Since(start)
				if !errors.Is(err, storeprotocol.ErrFenced) || elapsed < d+time.Second || elapsed > d+11*time.Second || f.calls > int(d/time.Second)+5 {
					t.Fatalf("elapsed=%v calls=%d err=%v", elapsed, f.calls, err)
				}
			})
		})
	}
}
