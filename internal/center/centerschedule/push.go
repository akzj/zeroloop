package centerschedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// ErrDraining indicates that no offer was claimed by this SendNext call.
var ErrDraining = errors.New("Executor session draining")

func (c *Connection) SendNext(ctx context.Context, wake <-chan struct{}, write func(centerprotocol.ExecutorFrame) error) error {
	return c.SendNextUntilDrain(ctx, wake, nil, write)
}

func (c *Connection) SendNextUntilDrain(ctx context.Context, wake <-chan struct{}, drain <-chan struct{}, write func(centerprotocol.ExecutorFrame) error) error {
	return c.SendWithCapacity(ctx, wake, drain, nil, 1, write)
}

func (c *Connection) SendWithCapacity(ctx context.Context, wake, drain, released <-chan struct{}, slots int, write func(centerprotocol.ExecutorFrame) error) error {
	for {
		// Once a claim starts, finish sending it even if drain arrives during the RPC.
		select {
		case <-drain:
			return ErrDraining
		default:
		}
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		dispatchID := hex.EncodeToString(random[:])
		prepared, err := c.store.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: c.session, Slots: slots, DispatchID: dispatchID})
		if err == nil {
			job := prepared.Job
			frame := centerprotocol.ExecutorFrame{
				Type: "offer", JobID: job.Spec.ID, DispatchID: dispatchID, ContentRef: job.Spec.ContentRef,
				Signed: prepared.Signed, Sealed: prepared.Sealed, StartBy: &job.StartBy,
			}
			if err := write(frame); err != nil {
				return c.uncertain(ctx, frame.JobID, dispatchID, err)
			}
			return nil
		}
		if !errors.Is(err, storeprotocol.ErrNotFound) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-drain:
			return ErrDraining
		case <-released:
		case _, ok := <-wake:
			if !ok {
				return context.Canceled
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
