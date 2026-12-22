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

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerschedule"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/coder/websocket"
)

const subprotocol = "zeroloop.executor.v1"
const recoverProtocol = "zeroloop.executor.v2"

type Handler struct {
	Identity          *centeridentity.Authenticator
	Scheduler         centerschedule.Scheduler
	ReconcileInterval time.Duration
	WatchHints        func(context.Context) <-chan centerschedule.Hint
}

// Mount only on the Executor TLS listener configured with that role's private
// roots and RequireAndVerifyClientCert, not the Web UI or Worker listener.
func (h Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != "/v1/executor" || r.URL.RawQuery != "" || r.URL.ForceQuery {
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
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{recoverProtocol, subprotocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	if ws.Subprotocol() != subprotocol && ws.Subprotocol() != recoverProtocol {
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
	write := func(frame outgoing) error {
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
	if ws.Subprotocol() == recoverProtocol {
		if err := recoverResults(ctx, ws, c, check, write); err != nil {
			return
		}
	}
	done := make(chan error, 4)
	resultWritten := make(chan struct{}, 1)
	var hints <-chan centerschedule.Hint
	if h.WatchHints != nil {
		hints = h.WatchHints(ctx)
	}
	go func() { done <- c.Drive(ctx, h.ReconcileInterval, hints) }()
	go func() {
		for ctx.Err() == nil {
			if err := c.WriteNext(ctx, func(offer centerschedule.Offer) error {
				return write(outgoing{Type: "offer", JobID: offer.JobID, DispatchID: offer.DispatchID, ContentRef: offer.ContentRef})
			}); err != nil {
				done <- err
				return
			}
			select {
			case <-resultWritten:
			case <-ctx.Done():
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
			var stored centerstore.Job
			var revision uint64
			switch frame.Type {
			case "accept":
				stored, err = c.Acknowledge(ctx, frame.JobID, frame.DispatchID)
			case "launch":
				revision, err = c.AuthorizeLaunch(ctx, frame.JobID, frame.DispatchID)
			case "result":
				stored, err = c.Finish(ctx, frame.JobID, frame.DispatchID, centerstore.Result{ExitCode: *frame.Result.ExitCode, LogsRef: frame.Result.LogsRef})
			default:
				err = errors.New("unsupported executor reply")
			}
			if err != nil {
				done <- err
				return
			}
			ack := outgoing{Type: frame.Type + "_ack", JobID: frame.JobID, DispatchID: frame.DispatchID, State: stored.State, Revision: revision}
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

type outgoing struct {
	Type       string               `json:"type"`
	JobID      string               `json:"job_id"`
	DispatchID string               `json:"dispatch_id"`
	ContentRef string               `json:"content_ref,omitempty"`
	State      centerstore.JobState `json:"state,omitempty"`
	Revision   uint64               `json:"revision,omitempty"`
}

type reply struct {
	Type       string `json:"type"`
	JobID      string `json:"job_id"`
	DispatchID string `json:"dispatch_id"`
	Result     *struct {
		ExitCode *int   `json:"exit_code"`
		LogsRef  string `json:"logs_ref"`
	} `json:"result"`
}

func decodeReply(kind websocket.MessageType, data []byte) (reply, error) {
	var f reply
	bad := errors.New("unsupported executor reply")
	if kind != websocket.MessageText || len(data) > 2048 {
		return f, bad
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil || d.Decode(new(any)) != io.EOF || f.JobID == "" || f.DispatchID == "" {
		return f, bad
	}
	if (f.Type == "accept" || f.Type == "launch") && f.Result == nil {
		return f, nil
	}
	if f.Type == "result" && f.Result != nil && f.Result.ExitCode != nil {
		return f, nil
	}
	return f, bad
}

func recoverResults(ctx context.Context, ws *websocket.Conn, c *centerschedule.Connection, check func() error, write func(outgoing) error) error {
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
		var ready reply
		if kind == websocket.MessageText && json.Unmarshal(data, &ready) == nil &&
			ready.Type == "ready" && ready.JobID == "" && ready.DispatchID == "" && ready.Result == nil {
			return nil
		}
		frame, err := decodeReply(kind, data)
		if err != nil || frame.Type != "result" {
			return errors.New("invalid result recovery message")
		}
		stored, err := c.Finish(ctx, frame.JobID, frame.DispatchID, centerstore.Result{ExitCode: *frame.Result.ExitCode, LogsRef: frame.Result.LogsRef})
		ack := outgoing{Type: "result_ack", JobID: frame.JobID, DispatchID: frame.DispatchID, State: stored.State}
		if errors.Is(err, centerstore.ErrConflict) || errors.Is(err, centerstore.ErrNotFound) {
			ack.Type = "result_conflict"
		} else if err != nil {
			return err
		}
		if err := write(ack); err != nil {
			return err
		}
	}
}
