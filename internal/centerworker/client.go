package centerworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/coder/websocket"
)

// TurnHandler produces assistant text for one user turn. Center mode injects
// a stub or the local Agent engine; the Worker never writes the Store.
type TurnHandler func(ctx context.Context, workspaceID, agentID, text string, owner centerpolicy.Subject) (string, error)

type turnContextKey struct{}

func TurnID(ctx context.Context) string {
	turn, _ := ctx.Value(turnContextKey{}).(userTurn)
	return turn.TurnID
}
func FromAgent(ctx context.Context) string {
	turn, _ := ctx.Value(turnContextKey{}).(userTurn)
	return turn.FromAgent
}

// Client dials the Center Worker listener and serves user_turn frames.
type Client struct {
	HTTP    *http.Client
	BaseURL string
	Turn    TurnHandler
}

func (c *Client) Run(ctx context.Context) error {
	if c.HTTP == nil || c.BaseURL == "" || c.Turn == nil {
		return ErrTurnFailed
	}
	ws, _, err := websocket.Dial(ctx, c.BaseURL+Path, &websocket.DialOptions{
		HTTPClient:   c.HTTP,
		Subprotocols: []string{Subprotocol},
	})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	if ws.Subprotocol() != Subprotocol {
		return ErrTurnFailed
	}
	ws.SetReadLimit(64 << 10)

	for {
		kind, data, err := ws.Read(ctx)
		if err != nil {
			return err
		}
		if kind != websocket.MessageText {
			return ErrTurnFailed
		}
		var turn userTurn
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&turn); err != nil || dec.Decode(new(any)) != io.EOF || turn.Type != "user_turn" {
			return ErrTurnFailed
		}
		turnCtx := context.WithValue(ctx, turnContextKey{}, turn)
		text, err := c.Turn(turnCtx, turn.WorkspaceID, turn.AgentID, turn.Text, turn.Owner)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		frameType := "assistant_turn"
		if errors.Is(err, ErrReplyDelivered) {
			frameType, text = "turn_delivered", ""
		} else if err != nil || text == "" {
			frameType, text = "turn_failed", ""
		}
		body, err := json.Marshal(assistantTurn{
			Type: frameType, TurnID: turn.TurnID,
			WorkspaceID: turn.WorkspaceID, AgentID: turn.AgentID, Text: text,
		})
		if err != nil {
			return err
		}
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = ws.Write(wctx, websocket.MessageText, body)
		cancel()
		if err != nil {
			return err
		}
		kind, data, err = ws.Read(ctx)
		if err != nil {
			return err
		}
		var ack assistantAck
		dec = json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if kind != websocket.MessageText || dec.Decode(&ack) != nil || dec.Decode(new(any)) != io.EOF ||
			ack.Type != "assistant_ack" || ack.TurnID != turn.TurnID {
			return ErrTurnFailed
		}
	}
}

// StubTurn returns a local Worker-side reply (not the Center echo stub).
func StubTurn(_ context.Context, _, _, text string, _ centerpolicy.Subject) (string, error) {
	return "worker: " + text, nil
}
