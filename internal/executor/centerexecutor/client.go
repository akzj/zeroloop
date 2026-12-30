package centerexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/pkg/transport"
)

var ErrResultConflict = errors.New("Executor result conflicts with committed dispatch")

// Dialer opens an authenticated channel and reports whether the peer supports drain.
type Dialer func(ctx context.Context, requestDrain bool) (conn transport.Channel, supportsDrain bool, err error)

// Client retains the replay guard and outbox callbacks across channel replacements.
type Client struct {
	// Stopping prevents accepting new work while an active result drains.
	Stopping <-chan struct{}
	Dial     Dialer
	Verify   func(centertask.Payload, []byte) error
	Execute  func(context.Context, Offer, centertask.Payload) (centerprotocol.Result, error)
	// Replay rejects relaunch of the same job ID. Nil defaults to an in-memory guard.
	Replay      centertask.ReplayGuard
	Recover     func(context.Context, func(Offer, centerprotocol.Result) error) error
	Acknowledge func(Offer) error
}

type Offer struct {
	JobID      string
	DispatchID string
	ContentRef string
	Sealed     json.RawMessage `json:"-"`
	StartBy    time.Time       `json:"-"`
	Cancelled  <-chan struct{} `json:"-"`
}

func (c *Client) Run(ctx context.Context) error { return c.RunWithDrain(ctx, nil) }

func (c *Client) RunWithDrain(ctx context.Context, changed <-chan struct{}) error {
	if c.Dial == nil || c.Verify == nil || c.Execute == nil {
		return errors.New("incomplete executor client")
	}
	ch, drain, err := c.Dial(ctx, changed != nil)
	if err != nil {
		return err
	}
	if !drain {
		changed = nil
	}
	return c.RunChannel(ctx, ch, changed)
}

// RunChannel owns a single authenticated channel. A non-nil drain signal
// means the peer supports graceful rotation. Use one channel at a time.
func (c *Client) RunChannel(ctx context.Context, conn transport.Channel, changed <-chan struct{}) error {
	if conn == nil {
		return errors.New("missing executor channel")
	}
	ctx, cancel := context.WithCancel(ctx)
	var received *offerReader
	var drain sync.WaitGroup
	var closeChannel sync.Once
	closeConn := func() { closeChannel.Do(func() { _ = conn.Close() }) }
	defer func() {
		cancel()
		closeConn()
		if received != nil {
			<-received.done
		}
		drain.Wait()
	}()
	if c.Verify == nil || c.Execute == nil {
		return errors.New("incomplete executor client")
	}
	if c.Replay == nil {
		c.Replay = centertask.NewMemoryReplay()
	}
	if c.Recover != nil {
		if err := c.Recover(ctx, func(offer Offer, result centerprotocol.Result) error {
			return c.finish(ctx, conn, func(ctx context.Context) (centerprotocol.ExecutorFrame, error) {
				return centerprotocol.ReceiveExecutorFrame(ctx, conn)
			}, offer, result)
		}); err != nil {
			return err
		}
	}
	select {
	case <-c.Stopping:
		return nil
	default:
	}
	if err := c.write(ctx, conn, centerprotocol.ExecutorReply{Type: "ready"}); err != nil {
		return err
	}
	received = newOfferReader(ctx, conn)
	read := received.read
	draining := make(chan struct{})
	if changed != nil {
		drain.Go(func() {
			select {
			case <-ctx.Done():
			case <-changed:
				close(draining)
				if err := c.write(ctx, conn, centerprotocol.ExecutorReply{Type: "drain"}); err != nil {
					closeConn()
				}
			}
		})
	}
	for {
		msg, err := received.next(ctx)
		if err != nil {
			return err
		}
		frame := msg.frame
		if frame.Type == "drain_ack" && frame.JobID == "" && frame.DispatchID == "" {
			select {
			case <-draining:
				return nil
			default:
				return errors.New("unexpected Executor drain acknowledgment")
			}
		}
		if frame.Type != "offer" || frame.JobID == "" || frame.DispatchID == "" {
			return errors.New("invalid offer")
		}
		if frame.ContentRef == "" || len(frame.Signed) == 0 || len(frame.Sealed) == 0 || frame.StartBy == nil ||
			frame.StartBy.After(time.Now().Add(centerprotocol.ExecutorStartWindow+time.Second)) {
			return errors.New("invalid Executor offer")
		}
		offer := Offer{
			JobID: frame.JobID, DispatchID: frame.DispatchID, ContentRef: frame.ContentRef,
			Sealed: frame.Sealed, StartBy: *frame.StartBy, Cancelled: msg.cancelled,
		}
		select {
		case <-c.Stopping:
			return c.finish(ctx, conn, read, offer, centerprotocol.Result{ExitCode: 125})
		default:
		}
		if !time.Now().Before(offer.StartBy) {
			if err := c.finish(ctx, conn, read, offer, centerprotocol.Result{ExitCode: 125}); err != nil {
				return err
			}
			continue
		}
		envelope, err := centertask.UnmarshalEnvelope(frame.Signed)
		if err != nil {
			return err
		}
		payload := envelope.Payload()
		if payload.JobID != offer.JobID || payload.Permission != offer.ContentRef || payload.Purpose != offer.ContentRef {
			return centertask.ErrInvalid
		}
		if err := c.Verify(payload, envelope.Signature); err != nil {
			if !errors.Is(err, centertask.ErrInvalid) && !errors.Is(err, centertask.ErrExpired) {
				return err
			}
			if err := c.finish(ctx, conn, read, offer, centerprotocol.Result{ExitCode: 125}); err != nil {
				return err
			}
			continue
		}
		if payload.ExpiresAt.Before(offer.StartBy) {
			offer.StartBy = payload.ExpiresAt
		}
		if err := c.Replay.Reserve(payload.JobID, payload.ExpiresAt); err != nil {
			return err
		}
		if err := c.write(ctx, conn, centerprotocol.ExecutorReply{Type: "received", JobID: offer.JobID, DispatchID: offer.DispatchID}); err != nil {
			return err
		}
		// Stop and join the heartbeat writer before sending a final result.
		stopBeat := make(chan struct{})
		beatDone := make(chan struct{})
		go func() {
			defer close(beatDone)
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-stopBeat:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := c.write(ctx, conn, centerprotocol.ExecutorReply{Type: "heartbeat", JobID: offer.JobID, DispatchID: offer.DispatchID}); err != nil {
						return
					}
				}
			}
		}()
		result, err := c.Execute(ctx, offer, payload)
		close(stopBeat)
		<-beatDone
		if err != nil {
			return err
		}
		if err := c.finish(ctx, conn, read, offer, result); err != nil {
			return err
		}
		if c.Acknowledge != nil {
			if err := c.Acknowledge(offer); err != nil {
				return err
			}
		}
	}
}

func (c *Client) finish(ctx context.Context, conn transport.Channel, read readFrame, offer Offer, result centerprotocol.Result) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	reply := centerprotocol.ExecutorReply{Type: "result", JobID: offer.JobID, DispatchID: offer.DispatchID, Result: &centerprotocol.ExecutorResult{
		TimedOut: result.TimedOut, Cancelled: result.Cancelled, ExitCode: &result.ExitCode, LogsRef: result.LogsRef,
	}}
	if err := centerprotocol.SendExecutorReply(ctx, conn, reply); err != nil {
		return err
	}
	ack, err := read(ctx)
	if err != nil {
		return err
	}
	if ack.JobID != offer.JobID || ack.DispatchID != offer.DispatchID {
		return errors.New("executor result receipt mismatch")
	}
	switch ack.Type {
	case "result_conflict":
		return ErrResultConflict
	case "result_ack":
		return nil
	default:
		return errors.New("unexpected executor result receipt")
	}
}

func (c *Client) write(ctx context.Context, conn transport.Channel, frame centerprotocol.ExecutorReply) error {
	writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return centerprotocol.SendExecutorReply(writeCtx, conn, frame)
}
