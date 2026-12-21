package centerexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/coder/websocket"
)

// Client is the Center-facing Executor adapter for zeroloop.executor.v1.
// Old Hub/SSH modes remain separate commands and must not share this client.
type Client struct {
	HTTP     *http.Client
	BaseURL  string // https://loopback-or-private/host:port
	Verify   func(centertask.Payload, []byte) error
	Launch   func(context.Context, Offer) (centertask.Payload, []byte, error)
	Execute  func(context.Context, Offer, centertask.Payload) (int, string, error)
	replay   centertask.ReplayGuard
}

type Offer struct {
	JobID      string
	DispatchID string
	ContentRef string
}

func (c *Client) Run(ctx context.Context) error {
	if c.HTTP == nil || c.BaseURL == "" || c.Verify == nil || c.Launch == nil || c.Execute == nil {
		return errors.New("incomplete executor client")
	}
	if c.replay == nil {
		c.replay = centertask.NewMemoryReplay()
	}
	conn, _, err := websocket.Dial(ctx, c.BaseURL+"/v1/executor", &websocket.DialOptions{
		HTTPClient:   c.HTTP,
		Subprotocols: []string{subprotocol},
	})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(8192)
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		if kind != websocket.MessageText {
			return errors.New("unexpected binary frame")
		}
		var frame outgoing
		if json.Unmarshal(data, &frame) != nil || frame.Type != "offer" || frame.JobID == "" || frame.DispatchID == "" {
			return errors.New("invalid offer")
		}
		offer := Offer{JobID: frame.JobID, DispatchID: frame.DispatchID, ContentRef: frame.ContentRef}
		if err := c.write(ctx, conn, map[string]string{"type": "accept", "job_id": offer.JobID, "dispatch_id": offer.DispatchID}); err != nil {
			return err
		}
		if _, err := c.readAck(ctx, conn, "accept_ack", offer); err != nil {
			return err
		}
		payload, sig, err := c.Launch(ctx, offer)
		if err != nil {
			return err
		}
		if err := c.Verify(payload, sig); err != nil {
			return err
		}
		if err := c.replay.Reserve(payload.JobID, payload.ExpiresAt); err != nil {
			return err
		}
		if err := c.write(ctx, conn, map[string]string{"type": "launch", "job_id": offer.JobID, "dispatch_id": offer.DispatchID}); err != nil {
			return err
		}
		if _, err := c.readAck(ctx, conn, "launch_ack", offer); err != nil {
			return err
		}
		code, logsRef, err := c.Execute(ctx, offer, payload)
		if err != nil {
			return err
		}
		body, err := json.Marshal(map[string]any{
			"type": "result", "job_id": offer.JobID, "dispatch_id": offer.DispatchID,
			"result": map[string]any{"exit_code": code, "logs_ref": logsRef},
		})
		if err != nil {
			return err
		}
		if err := conn.Write(ctx, websocket.MessageText, body); err != nil {
			return err
		}
		if _, err := c.readAck(ctx, conn, "result_ack", offer); err != nil {
			return err
		}
	}
}

func (c *Client) write(ctx context.Context, conn *websocket.Conn, frame map[string]string) error {
	body, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, body)
}

func (c *Client) readAck(ctx context.Context, conn *websocket.Conn, want string, offer Offer) (outgoing, error) {
	kind, data, err := conn.Read(ctx)
	if err != nil {
		return outgoing{}, err
	}
	var frame outgoing
	if kind != websocket.MessageText || json.Unmarshal(data, &frame) != nil || frame.Type != want || frame.JobID != offer.JobID || frame.DispatchID != offer.DispatchID {
		return outgoing{}, fmt.Errorf("unexpected ack %s", data)
	}
	return frame, nil
}
