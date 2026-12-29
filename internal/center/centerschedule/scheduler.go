package centerschedule

import (
	"context"
	"errors"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type Scheduler struct {
	CenterID  string
	Store     storeprotocol.Dispatch
	Authority centerpolicy.Authority
}

// Attach is called after authenticating the connection as executorID.
func (s Scheduler) Attach(ctx context.Context, executorID string) (*Connection, error) {
	session, err := s.Store.Attach(ctx, executorID, s.CenterID)
	if err != nil {
		return nil, err
	}
	return &Connection{store: s.Store, session: session}, nil
}

type Connection struct {
	store   storeprotocol.Dispatch
	session storeprotocol.Session
}

func (c *Connection) uncertain(ctx context.Context, jobID, dispatchID string, cause error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := c.store.MarkUnknown(cleanup, c.session, jobID, dispatchID)
	return errors.Join(cause, err)
}

func (c *Connection) Heartbeat(ctx context.Context, job, id string) error {
	_, err := c.store.Heartbeat(ctx, storeprotocol.DispatchRequest{Session: c.session, JobID: job, DispatchID: id})
	return err
}
func (c *Connection) Acknowledge(ctx context.Context, jobID, dispatchID string) (storeprotocol.Job, error) {
	return c.store.Acknowledge(ctx, c.session, jobID, dispatchID)
}

func (c *Connection) Finish(ctx context.Context, jobID, dispatchID string, result storeprotocol.Result) (storeprotocol.Job, error) {
	return c.store.Finish(ctx, c.session, jobID, dispatchID, result)
}

// Close fences the session. The expiry sweep handles unresolved jobs if Store is unreachable.
func (c *Connection) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return c.store.Detach(ctx, c.session)
}
