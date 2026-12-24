// Package centerexecutor implements the restricted Executor WSS adapter. It
// has no model, shell, registration, or peer messaging route.
package centerexecutor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/coder/websocket"
)

type Handler struct {
	Identity          *centeridentity.Authenticator
	Scheduler         centerschedule.Scheduler
	ReconcileInterval time.Duration
	WatchHints        func(context.Context) <-chan centerprotocol.DispatchHint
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
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{centerprotocol.ExecutorPushSubprotocol, centerprotocol.ExecutorRecoverySubprotocol, centerprotocol.ExecutorSubprotocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	push := ws.Subprotocol() == centerprotocol.ExecutorPushSubprotocol
	if !push && ws.Subprotocol() != centerprotocol.ExecutorSubprotocol && ws.Subprotocol() != centerprotocol.ExecutorRecoverySubprotocol {
		return
	}
	ws.SetReadLimit(2048)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c, err := h.Scheduler.Attach(ctx, principal.Node().ID, 8)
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
	if push || ws.Subprotocol() == centerprotocol.ExecutorRecoverySubprotocol {
		if err := recoverResults(ctx, ws, c, check, write); err != nil {
			return
		}
	}
	done := make(chan error, 4)
	resultWritten := make(chan struct{}, 1)
	var hints <-chan centerprotocol.DispatchHint
	if h.WatchHints != nil {
		hints = h.WatchHints(ctx)
	}
	next := func() error {
		return c.WriteNext(ctx, func(offer centerschedule.Offer) error {
			return write(centerprotocol.ExecutorFrame{Type: "offer", JobID: offer.JobID, DispatchID: offer.DispatchID, ContentRef: offer.ContentRef})
		})
	}
	var pushed centerprotocol.ExecutorFrame
	if push {
		next = func() error {
			return c.PushNext(ctx, h.ReconcileInterval, hints, func(frame centerprotocol.ExecutorFrame) error {
				pushed = centerprotocol.ExecutorFrame{Type: "cancel", JobID: frame.JobID, DispatchID: frame.DispatchID}
				return write(frame)
			})
		}
	} else {
		go func() { done <- c.Drive(ctx, h.ReconcileInterval, hints) }()
	}
	go func() {
		for ctx.Err() == nil {
			if err := next(); err != nil {
				done <- err
				return
			}
			if err := waitForResult(ctx, c, resultWritten, pushed, write); err != nil {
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
			var stored storeprotocol.Job
			var revision uint64
			switch frame.Type {
			case "received":
				if !push {
					done <- errors.New("unexpected pushed task acknowledgment")
					return
				}
				if _, err := c.Acknowledge(ctx, frame.JobID, frame.DispatchID); err != nil {
					done <- err
					return
				}
				continue
			case "accept":
				if push {
					err = errors.New("unexpected accept on pushed dispatch")
				} else {
					stored, err = c.Acknowledge(ctx, frame.JobID, frame.DispatchID)
				}
			case "launch":
				if push {
					err = errors.New("unexpected launch on pushed dispatch")
				} else {
					revision, err = c.AuthorizeLaunch(ctx, frame.JobID, frame.DispatchID)
				}
			case "result":
				stored, err = c.Finish(ctx, frame.JobID, frame.DispatchID, storeprotocol.Result{ExitCode: *frame.Result.ExitCode, LogsRef: frame.Result.LogsRef})
			default:
				err = errors.New("unsupported executor reply")
			}
			if err != nil {
				done <- err
				return
			}
			ack := centerprotocol.ExecutorFrame{Type: frame.Type + "_ack", JobID: frame.JobID, DispatchID: frame.DispatchID, State: stored.State, Revision: revision}
			if err := write(ack); err != nil {
				done <- err
				return
			}
			if frame.Type == "result" {
				select {
				case resultWritten <- struct{}{}:
				case <-ctx.Done():
					return
				}
			}
		}
		done <- ctx.Err()
	}()
	checkTick := time.NewTicker(h.ReconcileInterval)
	defer checkTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-checkTick.C:
			if check() != nil {
				return
			}
		}
	}
}

// Only the active pushed job needs cancellation checks. The result reader
// can still acknowledge completion while the writer is waiting here.
func waitForResult(ctx context.Context, c *centerschedule.Connection, result <-chan struct{}, cancel centerprotocol.ExecutorFrame, write func(centerprotocol.ExecutorFrame) error) error {
	var next <-chan time.Time
	if cancel.JobID != "" {
		tick := time.NewTicker(350 * time.Millisecond)
		defer tick.Stop()
		next = tick.C
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-result:
			return nil
		case <-next:
			stop, err := c.CancelRequested(ctx, cancel.JobID, cancel.DispatchID)
			if err != nil {
				return err
			}
			if stop {
				if err := write(cancel); err != nil {
					return err
				}
				next = nil
			}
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
	if err := d.Decode(&f); err != nil || d.Decode(new(any)) != io.EOF || f.JobID == "" || f.DispatchID == "" {
		return f, bad
	}
	if (f.Type == "accept" || f.Type == "launch" || f.Type == "received") && f.Result == nil {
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
		stored, err := c.Finish(ctx, frame.JobID, frame.DispatchID, storeprotocol.Result{ExitCode: *frame.Result.ExitCode, LogsRef: frame.Result.LogsRef})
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
