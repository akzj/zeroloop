// Package centerexecutor implements the restricted Executor WSS adapter. It
// has no model, shell, registration, or peer messaging route.
package centerexecutor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/coder/websocket"
)

type Handler struct {
	Monitor           *centeridentity.Monitor
	SubscribeCancel   func(string) (<-chan struct{}, func())
	Identity          *centeridentity.Authenticator
	Scheduler         centerschedule.Scheduler
	ReconcileInterval time.Duration
	Subscribe         func(string) (<-chan struct{}, func())
}

// Mount only on the Executor TLS listener configured with that role's private
// roots and RequireAndVerifyClientCert, not the Web UI or Worker listener.
func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != centerprotocol.ExecutorPath || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	if h.Identity == nil || h.Scheduler.Store == nil || h.ReconcileInterval <= 0 {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.TLS == nil {
		http.Error(w, "node TLS required", http.StatusUnauthorized)
		return
	}
	principal, err := h.Identity.Verify(r.Context(), *r.TLS)
	if err != nil || principal.Node().Role != centeridentity.Executor {
		http.Error(w, "node not admitted", http.StatusForbidden)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{centerprotocol.ExecutorDrainSubprotocol, centerprotocol.ExecutorSubprotocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	supportsDrain := ws.Subprotocol() == centerprotocol.ExecutorDrainSubprotocol
	if !supportsDrain && ws.Subprotocol() != centerprotocol.ExecutorSubprotocol {
		_ = ws.Close(websocket.StatusProtocolError, "Executor protocol required")
		return
	}
	ws.SetReadLimit(2048)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c, err := h.Scheduler.Attach(ctx, principal.Node().ID)
	if err != nil {
		return
	}
	defer func() {
		cancel()
		_ = ws.CloseNow()
		_ = c.Close()
	}()
	check := func() error { return h.Identity.Recheck(ctx, principal) }
	var writeMu sync.Mutex
	write := func(frame centerprotocol.ExecutorFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if err := check(); err != nil {
			return err
		}
		body, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		writeCtx, done := context.WithTimeout(ctx, 3*time.Second)
		defer done()
		return ws.Write(writeCtx, websocket.MessageText, body)
	}
	if err := recoverResults(ctx, ws, c, check, write); err != nil {
		return
	}
	done := make(chan error, 2)
	resultWritten := make(chan struct{}, 1)
	drain := make(chan struct{})
	var stopDispatch sync.Once
	var wake <-chan struct{}
	if h.Subscribe != nil {
		var unsubscribe func()
		wake, unsubscribe = h.Subscribe(principal.Node().ID)
		defer unsubscribe()
	}
	go func() {
		for ctx.Err() == nil {
			var cancellation centerprotocol.ExecutorFrame
			err := c.SendNextUntilDrain(ctx, wake, drain, func(frame centerprotocol.ExecutorFrame) error {
				cancellation = centerprotocol.ExecutorFrame{Type: "cancel", JobID: frame.JobID, DispatchID: frame.DispatchID}
				if err := write(frame); err != nil {
					return err
				}
				slog.Info("job.dispatched", "center_id", h.Scheduler.CenterID, "executor_id", principal.Node().ID, "job_id", frame.JobID, "dispatch_id", frame.DispatchID)
				return nil
			})
			if errors.Is(err, centerschedule.ErrDraining) {
				if err := write(centerprotocol.ExecutorFrame{Type: "drain_ack"}); err != nil {
					done <- err
				}
				return
			}
			if err != nil {
				done <- err
				return
			}
			if err := waitForResult(ctx, c, resultWritten, cancellation, write, h.SubscribeCancel); err != nil {
				done <- err
				return
			}
		}
		done <- ctx.Err()
	}()
	go func() {
		for ctx.Err() == nil {
			kind, data, err := ws.Read(ctx)
			if err != nil {
				done <- err
				return
			}
			if err := check(); err != nil {
				done <- err
				return
			}
			frame, err := decodeReply(kind, data)
			if err != nil {
				done <- err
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
			stored, err := c.Finish(ctx, frame.JobID, frame.DispatchID, storeprotocol.Result{TimedOut: frame.Result.TimedOut, Cancelled: frame.Result.Cancelled, ExitCode: *frame.Result.ExitCode, LogsRef: frame.Result.LogsRef})
			if err != nil {
				done <- err
				return
			}
			slog.Info("job.result_saved", "job_id", frame.JobID, "dispatch_id", frame.DispatchID, "state", stored.State, "cancelled", stored.Result.Cancelled)
			if err := write(centerprotocol.ExecutorFrame{Type: "result_ack", JobID: frame.JobID, DispatchID: frame.DispatchID, State: stored.State}); err != nil {
				done <- err
				return
			}
			select {
			case resultWritten <- struct{}{}:
			case <-ctx.Done():
				return
			}
		}
		done <- ctx.Err()
	}()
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
			return
		case <-done:
			return
		case <-invalid:
			return
		case <-checkTick:
			if check() != nil {
				return
			}
		}
	}
}

// Only the active pushed job needs cancellation checks. The result reader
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

func decodeReply(kind websocket.MessageType, data []byte) (centerprotocol.ExecutorReply, error) {
	var f centerprotocol.ExecutorReply
	bad := errors.New("unsupported executor reply")
	if kind != websocket.MessageText || len(data) > 2048 {
		return f, bad
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil || d.Decode(new(any)) != io.EOF {
		return f, bad
	}
	if f.Type == "drain" && f.JobID == "" && f.DispatchID == "" && f.Result == nil {
		return f, nil
	}
	if f.JobID == "" || f.DispatchID == "" {
		return f, bad
	}
	if (f.Type == "received" || f.Type == "heartbeat") && f.Result == nil {
		return f, nil
	}
	if f.Type == "result" && f.Result != nil && f.Result.ExitCode != nil {
		return f, nil
	}
	return f, bad
}

func recoverResults(ctx context.Context, ws *websocket.Conn, c *centerschedule.Connection, check func() error, write func(centerprotocol.ExecutorFrame) error) error {
	readCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		kind, data, err := ws.Read(readCtx)
		if err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		var ready centerprotocol.ExecutorReply
		if kind == websocket.MessageText && json.Unmarshal(data, &ready) == nil &&
			ready.Type == "ready" && ready.JobID == "" && ready.DispatchID == "" && ready.Result == nil {
			return nil
		}
		frame, err := decodeReply(kind, data)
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
