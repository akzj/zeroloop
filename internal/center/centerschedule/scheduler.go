package centerschedule

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type Notifier interface {
	Hint(centerprotocol.DispatchHint)
}

type Scheduler struct {
	CenterID  string
	Store     storeprotocol.Dispatch
	Notify    Notifier
	Authority centerpolicy.Authority
}

// Submit assumes the caller already checked the user, Worker signature, and
// target permissions. This slice has no command content or runtime listener.
func (s Scheduler) Submit(ctx context.Context, spec storeprotocol.JobSpec) (storeprotocol.Job, error) {
	if err := checkAuthorization(ctx, s.Authority, spec); err != nil {
		return storeprotocol.Job{}, err
	}
	job, err := s.Store.Submit(ctx, spec)
	if err == nil && s.Notify != nil {
		s.Notify.Hint(centerprotocol.DispatchHint{ExecutorID: spec.ExecutorID})
	}
	return job, err
}

// Attach is called only after authenticating the connection as executorID.
// The future network adapter must not let a peer supply a Session.
func (s Scheduler) Attach(ctx context.Context, executorID string, capacity int) (*Connection, error) {
	out, err := centerprotocol.NewOutbox[Offer](capacity)
	if err != nil {
		return nil, err
	}
	session, err := s.Store.Attach(ctx, executorID, s.CenterID)
	if err != nil {
		return nil, err
	}
	return &Connection{store: s.Store, authority: s.Authority, session: session, out: out, reserved: make(chan struct{}, capacity)}, nil
}

type Offer struct {
	JobID      string
	DispatchID string
	ContentRef string
}

type Connection struct {
	store     storeprotocol.Dispatch
	authority centerpolicy.Authority
	session   storeprotocol.Session
	out       *centerprotocol.Outbox[Offer]
	reserved  chan struct{}
}

// ReconcileOne is safe independently of hints. One successful claim permits
// only one offer. Even if enqueueing fails, a claim is never reissued. Call with
// a bounded context. An outbox at capacity does not reserve additional work.
func (c *Connection) ReconcileOne(ctx context.Context) (bool, error) {
	select {
	case c.reserved <- struct{}{}:
	default:
		return false, ctx.Err()
	}
	queued := false
	defer func() {
		if !queued {
			<-c.reserved
		}
	}()
	jobs, err := c.store.PendingFor(ctx, c.session, 1)
	if err != nil || len(jobs) == 0 {
		return false, err
	}
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return false, err
	}
	jobID, dispatchID := jobs[0].Spec.ID, hex.EncodeToString(bytes[:])
	job, err := c.store.Claim(ctx, c.session, jobID, dispatchID)
	if errors.Is(err, storeprotocol.ErrConflict) {
		return false, nil // Another reconciliation already claimed it.
	}
	if err != nil {
		return false, err
	}
	offer := Offer{JobID: jobID, DispatchID: dispatchID, ContentRef: job.Spec.ContentRef}
	if err := c.out.Send(ctx, offer); err != nil {
		return false, c.uncertain(ctx, offer, err)
	}
	queued = true
	return true, nil
}

// WriteNext is called by the adapter's single writer. It rechecks the session
// immediately before writing. A network write is not the application ACK, and
// this check cannot roll back bytes already being written; a future real
// Executor must check activation authority and replay protection at launch.
func (c *Connection) WriteNext(ctx context.Context, write func(Offer) error) error {
	offer, err := c.out.Take(ctx)
	if err != nil {
		return err
	}
	<-c.reserved
	job, err := c.store.Job(ctx, offer.JobID)
	if err != nil {
		return c.uncertain(ctx, offer, err)
	}
	if err := checkAuthorization(ctx, c.authority, job.Spec); err != nil {
		return c.uncertain(ctx, offer, err)
	}
	if err := c.store.CheckOffer(ctx, c.session, offer.JobID, offer.DispatchID); err != nil {
		return c.uncertain(ctx, offer, err)
	}
	if err := write(offer); err != nil {
		return c.uncertain(ctx, offer, err)
	}
	return nil
}

func (c *Connection) uncertain(ctx context.Context, offer Offer, cause error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := c.store.MarkUnknown(cleanup, c.session, offer.JobID, offer.DispatchID)
	return errors.Join(cause, err)
}

func (c *Connection) Acknowledge(ctx context.Context, jobID, dispatchID string) (storeprotocol.Job, error) {
	return c.store.Acknowledge(ctx, c.session, jobID, dispatchID)
}

// AuthorizeLaunch is the Executor start-before-run boundary. Authority
// unavailability fails closed; a revoked grant cannot launch even if an
// earlier offer was already written.
func (c *Connection) AuthorizeLaunch(ctx context.Context, jobID, dispatchID string) (uint64, error) {
	job, err := c.store.Job(ctx, jobID)
	if err != nil {
		return 0, err
	}
	if job.DispatchID != dispatchID || job.IssuedTo.ExecutorID != c.session.ExecutorID || job.IssuedTo.Epoch != c.session.Epoch {
		return 0, storeprotocol.ErrFenced
	}
	// Policy first so revocation fails closed even after offers are retired.
	if err := checkAuthorization(ctx, c.authority, job.Spec); err != nil {
		return 0, err
	}
	if job.State != storeprotocol.Claimed && job.State != storeprotocol.Accepted {
		return 0, storeprotocol.ErrConflict
	}
	if job.Spec.Authorization == (centerpolicy.Request{}) {
		return 0, nil
	}
	return centerpolicy.Check(ctx, c.authority, job.Spec.Authorization)
}

func (c *Connection) Finish(ctx context.Context, jobID, dispatchID string, result storeprotocol.Result) (storeprotocol.Job, error) {
	return c.store.Finish(ctx, c.session, jobID, dispatchID, result)
}

// Close drops queued offers and fences this connection. If Store is unreachable,
// its expiry sweep will eventually mark unresolved reservations unknown.
func (c *Connection) Close() error {
	_ = c.out.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return c.store.Detach(ctx, c.session)
}

// The unconfigured compatibility path handles only opaque, unauthoritative
// fixtures. Any job with an authorization request fails closed without policy.
func checkAuthorization(ctx context.Context, a centerpolicy.Authority, spec storeprotocol.JobSpec) error {
	if a == nil && spec.Authorization == (centerpolicy.Request{}) {
		return nil
	}
	if spec.Authorization.ExecutorID != spec.ExecutorID {
		return centerpolicy.ErrDenied
	}
	_, err := centerpolicy.Check(ctx, a, spec.Authorization)
	return err
}
