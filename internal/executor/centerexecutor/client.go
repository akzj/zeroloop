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
	Received   time.Time `json:"-"`
	SentUS     int64     `json:"-"`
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
	executionCtx := ctx
	ctx, cancel := context.WithCancel(ctx)
	limit := 1
	if parallel, ok := conn.(parallelChannel); ok {
		limit = parallel.slots
	}
	conn = &serialWriter{Channel: conn}
	var drain sync.WaitGroup
	var closeChannel sync.Once
	closeConn := func() { closeChannel.Do(func() { _ = conn.Close() }) }
	defer func() {
		cancel()
		closeConn()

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
	type key struct{ job, dispatch string }
	active := make(map[key]*dispatch)
	failure := make(chan error, 1)
	for {
		frame, err := centerprotocol.ReceiveExecutorFrame(ctx, conn)
		received := time.Now()
		if err != nil {
			select {
			case cause := <-failure:
				return cause
			default:
				return err
			}
		}
		id := key{frame.JobID, frame.DispatchID}
		job := active[id]
		switch frame.Type {
		case "drain_ack":
			if id != (key{}) || len(active) != 0 {
				return errors.New("premature drain acknowledgment")
			}
			select {
			case <-draining:
				return nil
			default:
				return errors.New("unexpected Executor drain acknowledgment")
			}
		case "cancel":
			if job != nil {
				job.once.Do(func() { close(job.stop) })
			}
		case "result_ack", "result_conflict":
			if job == nil || !job.reporting.Load() {
				return errors.New("executor result receipt mismatch")
			}
			select {
			case job.ack <- frame:
			case <-job.done:
				return job.err
			case <-ctx.Done():
				return ctx.Err()
			}
			<-job.done
			if job.err != nil {
				return job.err
			}
			delete(active, id)
		case "offer":
			if job != nil || len(active) >= limit || id.job == "" || id.dispatch == "" {
				return errors.New("invalid offer")
			}
			envelope, err := centertask.UnmarshalEnvelope(frame.Signed)
			if err != nil {
				return err
			}
			file := envelope.ParamsHash == centertask.FileParamsHash()
			if limit == centerprotocol.ExecutorCombinedSlots {
				available := centerprotocol.ExecutorSlots
				if file {
					available = centerprotocol.ExecutorFileSlots
				}
				for _, other := range active {
					if other.file == file {
						available--
					}
				}
				if available <= 0 {
					return errors.New("execution class at capacity")
				}
			}
			job = &dispatch{received: received, file: file, stop: make(chan struct{}), ack: make(chan centerprotocol.ExecutorFrame), done: make(chan struct{})}
			active[id] = job
			drain.Go(func() {
				defer close(job.done)
				job.err = c.runOffer(ctx, executionCtx, conn, frame, envelope, job)
				if job.err != nil {
					select {
					case failure <- job.err:
					default:
					}
					closeConn()
				}
			})
		default:
			return errors.New("unexpected executor frame")
		}
	}
}

func (c *Client) runOffer(ctx, executionCtx context.Context, conn transport.Channel, frame centerprotocol.ExecutorFrame, envelope centertask.Envelope, job *dispatch) error {
	if frame.ContentRef == "" || len(frame.Signed) == 0 || len(frame.Sealed) == 0 || frame.StartBy == nil ||
		frame.StartBy.After(time.Now().Add(centerprotocol.ExecutorStartWindow+time.Second)) {
		return errors.New("invalid Executor offer")
	}
	offer := Offer{Received: job.received, SentUS: frame.SentUS,
		JobID: frame.JobID, DispatchID: frame.DispatchID, ContentRef: frame.ContentRef,
		Sealed: frame.Sealed, StartBy: *frame.StartBy, Cancelled: job.stop,
	}
	report := func(result centerprotocol.Result) error {
		job.reporting.Store(true)
		return c.finish(ctx, conn, job.read, offer, result)
	}
	select {
	case <-c.Stopping:
		return report(centerprotocol.Result{ExitCode: 125})
	default:
	}
	if !time.Now().Before(offer.StartBy) {
		return report(centerprotocol.Result{ExitCode: 125})
	}
	payload := envelope.Payload()
	if payload.JobID != offer.JobID || payload.Permission != offer.ContentRef || payload.Purpose != offer.ContentRef {
		return centertask.ErrInvalid
	}
	if err := c.Verify(payload, envelope.Signature); err != nil {
		if !errors.Is(err, centertask.ErrInvalid) && !errors.Is(err, centertask.ErrExpired) {
			return err
		}
		return report(centerprotocol.Result{ExitCode: 125})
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
	result, err := c.Execute(executionCtx, offer, payload)
	close(stopBeat)
	<-beatDone
	if err != nil {
		return err
	}
	if err := report(result); err != nil {
		return err
	}
	if c.Acknowledge != nil {
		if err := c.Acknowledge(offer); err != nil {
			return err
		}
	}

	return nil
}

func (c *Client) finish(ctx context.Context, conn transport.Channel, read readFrame, offer Offer, result centerprotocol.Result) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	reply := centerprotocol.ExecutorReply{Type: "result", JobID: offer.JobID, DispatchID: offer.DispatchID, Result: &centerprotocol.ExecutorResult{
		TimedOut: result.TimedOut, Cancelled: result.Cancelled, ExitCode: &result.ExitCode, LogsRef: result.LogsRef,
	}}
	if offer.SentUS > 0 {
		reply.Result.Trace = result.Trace
		reply.Result.SentUS = time.Now().UnixMicro()
		if offer.Received.UnixMicro() >= offer.SentUS {
			reply.Result.Trace.Dispatch = max(1, offer.Received.Sub(time.UnixMicro(offer.SentUS)))
		}
	}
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
