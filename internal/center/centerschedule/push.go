package centerschedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type pushStore interface {
	PrepareDispatch(context.Context, storeprotocol.DispatchRequest) (storeprotocol.PreparedDispatch, error)
}

func (c *Connection) PushNext(ctx context.Context, interval time.Duration, hints <-chan centerprotocol.DispatchHint, write func(centerprotocol.ExecutorFrame) error) error {
	store, ok := c.store.(pushStore)
	if !ok {
		return storeprotocol.ErrUnavailable
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		dispatchID := hex.EncodeToString(random[:])
		prepared, err := store.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: c.session, DispatchID: dispatchID})
		if err == nil {
			job := prepared.Job
			frame := centerprotocol.ExecutorFrame{
				Type: "offer", JobID: job.Spec.ID, DispatchID: dispatchID, ContentRef: job.Spec.ContentRef,
				Signed: prepared.Signed, Sealed: prepared.Sealed, StartBy: &job.StartBy,
			}
			if err := write(frame); err != nil {
				return c.uncertain(ctx, Offer{JobID: frame.JobID, DispatchID: dispatchID}, err)
			}
			return nil
		}
		if !errors.Is(err, storeprotocol.ErrNotFound) {
			return err
		}
		waiting := true
		for waiting {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				waiting = false
			case hint, live := <-hints:
				if !live {
					hints = nil
				} else if hint.ExecutorID == c.session.ExecutorID {
					waiting = false
				}
			}
		}
	}
}

// CancelRequested reads the latest cancellation state for this delivery.
func (c *Connection) CancelRequested(ctx context.Context, jobID, dispatchID string) (bool, error) {
	job, err := c.store.Job(ctx, jobID)
	if err != nil {
		return false, err
	}
	if job.IssuedTo != c.session || job.DispatchID != dispatchID {
		return false, storeprotocol.ErrFenced
	}
	return job.CancelRequested && job.State != storeprotocol.Finished, nil
}
