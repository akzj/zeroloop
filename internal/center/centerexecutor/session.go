package centerexecutor

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/pkg/transport"
)

// ServeChannel owns one authenticated channel. The scheduler owns dispatch
// leases and reconciliation. A reconnect must present a verified principal.
func (h Handler) ServeChannel(ctx context.Context, principal centeridentity.Principal, conn transport.Channel, supportsDrain bool) error {
	return h.serveChannel(ctx, principal, conn, supportsDrain, 1)
}

func (h Handler) serveChannel(ctx context.Context, principal centeridentity.Principal, conn transport.Channel, supportsDrain bool, slots int) error {
	if conn == nil {
		return errors.New("missing executor channel")
	}
	ctx, cancel := context.WithCancel(ctx)
	var c *centerschedule.Connection
	var pumps sync.WaitGroup
	defer func() {
		cancel()
		_ = conn.Close()
		pumps.Wait()
		if c != nil {
			_ = c.Close()
		}
	}()
	if h.Identity == nil || h.Scheduler.Store == nil || h.ReconcileInterval <= 0 {
		return errors.New("incomplete executor handler")
	}
	if principal.Node().Role != centeridentity.Executor {
		return centeridentity.ErrDenied
	}
	check := func() error { return h.Identity.Recheck(ctx, principal) }
	if err := check(); err != nil {
		return err
	}
	var err error
	c, err = h.Scheduler.Attach(ctx, principal.Node().ID)
	if err != nil {
		return err
	}
	var writeMu sync.Mutex
	write := func(frame centerprotocol.ExecutorFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if err := check(); err != nil {
			return err
		}
		writeCtx, done := context.WithTimeout(ctx, 3*time.Second)
		defer done()
		if frame.Type == "offer" {
			frame.SentUS = time.Now().UnixMicro()
		}
		return centerprotocol.SendExecutorFrame(writeCtx, conn, frame)
	}
	if err := recoverResults(ctx, conn, c, check, write); err != nil {
		return err
	}
	done := make(chan error, slots+2)
	capacity := make(chan struct{}, slots)
	released := make(chan struct{}, 1)
	type key struct{ job, dispatch string }
	var mu sync.Mutex
	pending := make(map[key]chan struct{})
	drain := make(chan struct{})
	var stopDispatch sync.Once
	var wake <-chan struct{}
	if h.Subscribe != nil {
		var unsubscribe func()
		wake, unsubscribe = h.Subscribe(principal.Node().ID)
		defer unsubscribe()
	}
	pumps.Go(func() {
		var active sync.WaitGroup
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case capacity <- struct{}{}:
			}
			err := c.SendWithCapacity(ctx, wake, drain, released, slots, func(frame centerprotocol.ExecutorFrame) error {
				id := key{frame.JobID, frame.DispatchID}
				ack := make(chan struct{})
				mu.Lock()
				pending[id] = ack
				mu.Unlock()
				if err := write(frame); err != nil {
					return err
				}
				slog.Info("job.dispatched", "center_id", h.Scheduler.CenterID, "executor_id", principal.Node().ID, "job_id", frame.JobID, "dispatch_id", frame.DispatchID)
				cancellation := centerprotocol.ExecutorFrame{Type: "cancel", JobID: frame.JobID, DispatchID: frame.DispatchID}
				active.Add(1)
				pumps.Go(func() {
					defer active.Done()
					defer func() { <-capacity }()
					if err := waitForResult(ctx, c, ack, cancellation, write, h.SubscribeCancel); err != nil {
						select {
						case done <- err:
						case <-ctx.Done():
						}
					}
				})
				return nil
			})
			if errors.Is(err, centerschedule.ErrDraining) {
				active.Wait()
				if err := write(centerprotocol.ExecutorFrame{Type: "drain_ack"}); err != nil {
					done <- err
				}
				return
			}
			if err != nil {
				done <- err
				return
			}
		}
	})
	pumps.Go(func() {
		for ctx.Err() == nil {
			data, err := conn.Receive(ctx)
			received := time.Now()
			if err != nil {
				done <- err
				return
			}
			if err := check(); err != nil {
				done <- err
				return
			}
			frame, err := centerprotocol.DecodeExecutorReply(data)
			if err != nil {
				done <- err
				return
			}
			if frame.Type == "ready" {
				done <- errors.New("unexpected executor ready")
				return
			}
			if frame.Type == "drain" {
				if !supportsDrain {
					done <- errors.New("Executor drain protocol required")
					return
				}
				stopDispatch.Do(func() { close(drain) })
				continue
			}
			if frame.Type == "heartbeat" {
				if err := c.Heartbeat(ctx, frame.JobID, frame.DispatchID); err != nil {
					done <- err
					return
				}
				continue
			}
			if frame.Type == "received" {
				if _, err := c.Acknowledge(ctx, frame.JobID, frame.DispatchID); err != nil {
					done <- err
					return
				}
				continue
			}
			id := key{frame.JobID, frame.DispatchID}
			mu.Lock()
			ack := pending[id]
			delete(pending, id)
			mu.Unlock()
			if ack == nil {
				done <- errors.New("unexpected executor result")
				return
			}
			tr := frame.Result.Trace
			tr.Return = 0
			if sent := frame.Result.SentUS; sent > 0 && received.UnixMicro() >= sent {
				tr.Return = max(1, received.Sub(time.UnixMicro(sent)))
			} else {
				tr.Dispatch = 0
			}
			stored, err := c.Finish(ctx, frame.JobID, frame.DispatchID, storeprotocol.Result{Trace: tr, TimedOut: frame.Result.TimedOut, Cancelled: frame.Result.Cancelled, ExitCode: *frame.Result.ExitCode, LogsRef: frame.Result.LogsRef})
			if err != nil {
				done <- err
				return
			}
			slog.Info("job.result_saved", "job_id", frame.JobID, "dispatch_id", frame.DispatchID, "state", stored.State, "cancelled", stored.Result.Cancelled)
			if err := write(centerprotocol.ExecutorFrame{Type: "result_ack", JobID: frame.JobID, DispatchID: frame.DispatchID, State: stored.State}); err != nil {
				done <- err
				return
			}
			close(ack)
			if slots == centerprotocol.ExecutorCombinedSlots {
				select {
				case released <- struct{}{}:
				default:
				}
			}
		}
		done <- ctx.Err()
	})
	var invalid <-chan struct{}
	var checkTick <-chan time.Time
	if h.Monitor != nil {
		revoked, stop := h.Monitor.Watch(principal)
		defer stop()
		invalid = revoked
	} else {
		tick := time.NewTicker(h.ReconcileInterval)
		defer tick.Stop()
		checkTick = tick.C
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-done:
			return err
		case <-invalid:
			return centeridentity.ErrDenied
		case <-checkTick:
			if err := check(); err != nil {
				return err
			}
		}
	}
}

// Each in-flight dispatch owns its cancellation subscription. The result reader
// can still acknowledge completion while the writer is waiting here.
func waitForResult(ctx context.Context, c *centerschedule.Connection, result <-chan struct{}, cancel centerprotocol.ExecutorFrame, write func(centerprotocol.ExecutorFrame) error, subscribe func(string) (<-chan struct{}, func())) error {
	var wake <-chan struct{}
	if subscribe != nil {
		var unsubscribe func()
		wake, unsubscribe = subscribe(cancel.JobID)
		defer unsubscribe()
	}
	// Register first, then check once to cover cancellation during dispatch.
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		stop, err := c.CancelRequested(ctx, cancel.JobID, cancel.DispatchID)
		if err != nil {
			return err
		}
		if stop {
			if err := write(cancel); err != nil {
				return err
			}
			slog.Info("job.cancel_sent", "job_id", cancel.JobID, "dispatch_id", cancel.DispatchID)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-result:
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-result:
			return nil
		case <-wake:
		case <-tick.C:
		}
	}
}

func recoverResults(ctx context.Context, conn transport.Channel, c *centerschedule.Connection, check func() error, write func(centerprotocol.ExecutorFrame) error) error {
	readCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		data, err := conn.Receive(readCtx)
		if err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		frame, err := centerprotocol.DecodeExecutorReply(data)
		if err == nil && frame.Type == "ready" {
			return nil
		}
		if err != nil || frame.Type != "result" {
			return errors.New("invalid result recovery message")
		}
		stored, err := c.Finish(ctx, frame.JobID, frame.DispatchID, storeprotocol.Result{TimedOut: frame.Result.TimedOut, Cancelled: frame.Result.Cancelled, ExitCode: *frame.Result.ExitCode, LogsRef: frame.Result.LogsRef})
		if err == nil {
			slog.Info("job.result_recovered", "job_id", frame.JobID, "dispatch_id", frame.DispatchID, "cancelled", stored.Result.Cancelled)
		}
		ack := centerprotocol.ExecutorFrame{Type: "result_ack", JobID: frame.JobID, DispatchID: frame.DispatchID, State: stored.State}
		if errors.Is(err, storeprotocol.ErrConflict) || errors.Is(err, storeprotocol.ErrNotFound) {
			ack.Type = "result_conflict"
		} else if err != nil {
			return err
		}
		if err := write(ack); err != nil {
			return err
		}
	}
}
