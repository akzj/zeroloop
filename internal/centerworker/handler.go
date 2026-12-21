// Package centerworker implements the restricted Worker WSS adapter for
// product chat turns. Center alone writes the Store; the Worker never sees
// the Store socket.
package centerworker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/coder/websocket"
)

const (
	Subprotocol = "zeroloop.worker.v1"
	Path        = "/v1/worker"
)

var (
	ErrNoWorker       = errors.New("no worker attached")
	ErrTurnFailed     = errors.New("worker turn failed")
	ErrReplyDelivered = errors.New("reply already delivered to the user")
)

type ChatStore interface {
	AppendMessage(ctx context.Context, owner centerpolicy.Subject, msg centerstore.ChatMessage) (centerstore.ChatMessage, error)
}

// Hub admits one Worker connection and bridges Web ReplyHook calls to it.
type Hub struct {
	Identity *centeridentity.Authenticator
	Store    ChatStore
	Timeout  time.Duration

	mu      sync.Mutex
	session *session
}

type session struct {
	id        string
	cancel    context.CancelFunc
	send      chan pendingTurn
	closed    chan struct{}
	turn      userTurn
	delivered bool
}

type pendingTurn struct {
	frame  userTurn
	result chan turnResult
}

type turnResult struct {
	text string
	err  error
}

type userTurn struct {
	Type        string               `json:"type"`
	TurnID      string               `json:"turn_id"`
	WorkspaceID string               `json:"workspace_id"`
	AgentID     string               `json:"agent_id"`
	Text        string               `json:"text"`
	Owner       centerpolicy.Subject `json:"owner"`
	FromAgent   string               `json:"from_agent,omitempty"`
	PeerDepth   int                  `json:"peer_depth,omitempty"`
}

type assistantTurn struct {
	Type        string `json:"type"`
	TurnID      string `json:"turn_id"`
	WorkspaceID string `json:"workspace_id"`
	AgentID     string `json:"agent_id"`
	Text        string `json:"text"`
}

type assistantAck struct {
	Type   string `json:"type"`
	TurnID string `json:"turn_id"`
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != Path || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	if h.Identity == nil || h.Store == nil {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.TLS == nil {
		http.Error(w, "node TLS required", http.StatusUnauthorized)
		return
	}
	principal, err := h.Identity.Verify(r.Context(), *r.TLS)
	if err != nil || principal.Node().Role != centeridentity.Worker {
		http.Error(w, "node not admitted", http.StatusForbidden)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Subprotocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	if ws.Subprotocol() != Subprotocol {
		return
	}
	ws.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	sess := &session{
		id:     principal.Node().ID,
		cancel: cancel,
		send:   make(chan pendingTurn),
		closed: make(chan struct{}),
	}
	if !h.attach(sess) {
		return
	}
	defer h.detach(sess)

	check := func() error { return h.Identity.Recheck(ctx, principal) }
	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if err := check(); err != nil {
			return err
		}
		body, err := json.Marshal(v)
		if err != nil {
			return err
		}
		wctx, done := context.WithTimeout(ctx, 3*time.Second)
		defer done()
		return ws.Write(wctx, websocket.MessageText, body)
	}

	replies := make(chan assistantTurn, 1)
	done := make(chan error, 2)
	go func() {
		for {
			kind, data, err := ws.Read(ctx)
			if err != nil {
				done <- err
				return
			}
			if err := check(); err != nil {
				done <- err
				return
			}
			if kind != websocket.MessageText {
				done <- ErrTurnFailed
				return
			}
			var frame assistantTurn
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&frame); err != nil || dec.Decode(new(any)) != io.EOF ||
				frame.TurnID == "" {
				done <- ErrTurnFailed
				return
			}
			success := frame.Type == "assistant_turn" && frame.Text != ""
			failed := (frame.Type == "turn_failed" || frame.Type == "turn_delivered") && frame.Text == ""
			if !success && !failed {
				done <- ErrTurnFailed
				return
			}
			select {
			case replies <- frame:
			case <-ctx.Done():
				done <- ctx.Err()
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case err := <-done:
			_ = err
			return
		case turn := <-sess.send:
			h.mu.Lock()
			sess.turn = turn.frame
			sess.delivered = false
			h.mu.Unlock()
			if err := writeJSON(turn.frame); err != nil {
				turn.result <- turnResult{err: err}
				return
			}
			timeout := h.Timeout
			if timeout <= 0 {
				timeout = 15 * time.Second
			}
			timer := time.NewTimer(timeout)
			select {
			case <-ctx.Done():
				timer.Stop()
				turn.result <- turnResult{err: ctx.Err()}
				return
			case err := <-done:
				timer.Stop()
				turn.result <- turnResult{err: err}
				return
			case reply := <-replies:
				timer.Stop()
				if reply.TurnID != turn.frame.TurnID || reply.WorkspaceID != turn.frame.WorkspaceID || reply.AgentID != turn.frame.AgentID {
					turn.result <- turnResult{err: ErrTurnFailed}
					return
				}
				if err := writeJSON(assistantAck{Type: "assistant_ack", TurnID: reply.TurnID}); err != nil {
					turn.result <- turnResult{err: err}
					return
				}
				if reply.Type == "turn_failed" {
					turn.result <- turnResult{err: ErrTurnFailed}
					continue
				}
				if reply.Type == "turn_delivered" {
					h.mu.Lock()
					delivered := sess.delivered && sess.turn.TurnID == reply.TurnID
					h.mu.Unlock()
					if !delivered {
						turn.result <- turnResult{err: ErrTurnFailed}
						continue
					}
				}
				turn.result <- turnResult{text: reply.Text}
			case <-timer.C:
				turn.result <- turnResult{err: ErrTurnFailed}
				return
			}
		}
	}
}

// Scope resolves a side request against an active turn on the same Worker.
func (h *Hub) Scope(workerID, turnID string) (centerstore.JobScope, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.session
	if s == nil || s.id != workerID || turnID == "" || s.turn.TurnID != turnID {
		return centerstore.JobScope{}, false
	}
	return centerstore.JobScope{User: s.turn.Owner, WorkspaceID: s.turn.WorkspaceID, AgentID: s.turn.AgentID, TurnID: turnID, PeerDepth: s.turn.PeerDepth}, true
}

func (h *Hub) Ready() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session != nil && h.session.turn.TurnID == ""
}
func (h *Hub) MarkDelivered(turnID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.session; s != nil && s.turn.TurnID == turnID {
		s.delivered = true
	}
}

func (h *Hub) attach(s *session) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.session != nil {
		return false
	}
	h.session = s
	return true
}

func (h *Hub) detach(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.session == s {
		h.session = nil
	}
	close(s.closed)
	s.cancel()
}

// Reply implements the Center chat ReplyHook: forward to the attached Worker
// and persist the assistant message. No silent echo fallback.
func (h *Hub) Reply(ctx context.Context, owner centerpolicy.Subject, user centerstore.ChatMessage) error {
	h.mu.Lock()
	sess := h.session
	h.mu.Unlock()
	if sess == nil {
		return ErrNoWorker
	}
	turnID, err := newTurnID()
	if err != nil {
		return centerstore.ErrUnavailable
	}
	defer func() {
		h.mu.Lock()
		if sess.turn.TurnID == turnID {
			sess.turn = userTurn{}
		}
		h.mu.Unlock()
	}()
	req := pendingTurn{
		frame: userTurn{
			Type: "user_turn", TurnID: turnID,
			WorkspaceID: user.WorkspaceID, AgentID: user.AgentID,
			Text: user.Text, Owner: owner, FromAgent: user.FromAgent, PeerDepth: user.PeerDepth,
		},
		result: make(chan turnResult, 1),
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-sess.closed:
		return ErrNoWorker
	case sess.send <- req:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-sess.closed:
		return ErrNoWorker
	case out := <-req.result:
		if out.err != nil {
			return fmt.Errorf("%w: %v", ErrTurnFailed, out.err)
		}
		if out.text == "" {
			return nil
		}
		_, err := h.Store.AppendMessage(ctx, owner, centerstore.ChatMessage{
			WorkspaceID: user.WorkspaceID,
			AgentID:     user.AgentID,
			Kind:        centerstore.ChatAssistant,
			Text:        out.text,
		})
		return err
	}
}

func newTurnID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
