package centerexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/coder/websocket"
)

// Client is the Center-facing Executor adapter for zeroloop.executor.v1.
var ErrResultConflict = errors.New("Executor result conflicts with committed dispatch")

type Client struct {
	Push    bool
	HTTP    *http.Client
	BaseURL string // https://loopback-or-private/host:port
	Verify  func(centertask.Payload, []byte) error
	Launch  func(context.Context, Offer) (centertask.Payload, []byte, error)
	Execute func(context.Context, Offer, centertask.Payload) (int, string, error)
	// Replay rejects relaunch of the same job ID. Nil defaults to an in-memory guard.
	Replay      centertask.ReplayGuard
	Recover     func(context.Context, func(Offer, int, string) error) error
	Acknowledge func(Offer) error
}

type Offer struct {
	JobID      string
	DispatchID string
	ContentRef string
	Pushed     *PushedOffer `json:"-"`
}

func (c *Client) Run(ctx context.Context) error {
	if c.HTTP == nil || c.BaseURL == "" || c.Verify == nil || c.Launch == nil || c.Execute == nil {
		return errors.New("incomplete executor client")
	}
	if c.Replay == nil {
		c.Replay = centertask.NewMemoryReplay()
	}
	protocol := centerprotocol.ExecutorSubprotocol
	if c.Recover != nil {
		protocol = centerprotocol.ExecutorRecoverySubprotocol
	}
	protocols := []string{protocol}
	if c.Push && c.Recover != nil {
		protocols = append([]string{centerprotocol.ExecutorPushSubprotocol}, protocols...)
	}
	conn, _, err := websocket.Dial(ctx, c.BaseURL+centerprotocol.ExecutorPath, &websocket.DialOptions{
		HTTPClient:   c.HTTP,
		Subprotocols: protocols,
	})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(8192)
	push := c.Push && conn.Subprotocol() == centerprotocol.ExecutorPushSubprotocol
	if push {
		conn.SetReadLimit(centerprotocol.ExecutorPushFrameLimit)
	}
	if !push && conn.Subprotocol() != protocol {
		return errors.New("Executor protocol mismatch")
	}
	if c.Recover != nil {
		if err := c.Recover(ctx, func(offer Offer, code int, ref string) error {
			return c.finish(ctx, conn, conn.Read, offer, code, ref)
		}); err != nil {
			return err
		}
		if err := c.write(ctx, conn, map[string]string{"type": "ready"}); err != nil {
			return err
		}
	}
	read := conn.Read
	var received *pushReader
	if push {
		received = newPushReader(ctx, conn)
		defer received.close()
		read = received.read
	}
	for {
		kind, data, err := read(ctx)
		if err != nil {
			return err
		}
		if kind != websocket.MessageText {
			return errors.New("unexpected binary frame")
		}
		var frame centerprotocol.ExecutorFrame
		if json.Unmarshal(data, &frame) != nil || frame.Type != "offer" || frame.JobID == "" || frame.DispatchID == "" {
			return errors.New("invalid offer")
		}
		offer := Offer{JobID: frame.JobID, DispatchID: frame.DispatchID, ContentRef: frame.ContentRef}
		if push {
			if len(frame.Signed) == 0 || len(frame.Sealed) == 0 || frame.StartBy == nil ||
				frame.StartBy.After(time.Now().Add(centerprotocol.ExecutorStartWindow+time.Second)) {
				return errors.New("invalid pushed offer")
			}
			offer.Pushed = &PushedOffer{Signed: frame.Signed, Sealed: frame.Sealed, StartBy: *frame.StartBy,
				Cancelled: received.cancellation(frame.JobID, frame.DispatchID)}
			if !time.Now().Before(offer.Pushed.StartBy) {
				if err := c.finish(ctx, conn, read, offer, 125, ""); err != nil {
					return err
				}
				continue
			}
		} else {
			if err := c.write(ctx, conn, map[string]string{"type": "accept", "job_id": offer.JobID, "dispatch_id": offer.DispatchID}); err != nil {
				return err
			}
			if _, err := c.readAck(ctx, read, "accept_ack", offer); err != nil {
				return err
			}
		}
		payload, sig, err := c.Launch(ctx, offer)
		if err != nil {
			return err
		}
		if err := c.Verify(payload, sig); err != nil {
			if !errors.Is(err, centertask.ErrInvalid) && !errors.Is(err, centertask.ErrExpired) {
				return err
			}
			if err := c.finish(ctx, conn, read, offer, 125, ""); err != nil {
				return err
			}
			continue
		}
		if push && payload.ExpiresAt.Before(offer.Pushed.StartBy) {
			offer.Pushed.StartBy = payload.ExpiresAt
		}
		if err := c.Replay.Reserve(payload.JobID, payload.ExpiresAt); err != nil {
			return err
		}
		if push {
			if err := c.write(ctx, conn, map[string]string{"type": "received", "job_id": offer.JobID, "dispatch_id": offer.DispatchID}); err != nil {
				return err
			}
		} else {
			if err := c.write(ctx, conn, map[string]string{"type": "launch", "job_id": offer.JobID, "dispatch_id": offer.DispatchID}); err != nil {
				return err
			}
			if _, err := c.readAck(ctx, read, "launch_ack", offer); err != nil {
				return err
			}
		}
		code, logsRef, err := c.Execute(ctx, offer, payload)
		if err != nil {
			return err
		}
		if err := c.finish(ctx, conn, read, offer, code, logsRef); err != nil {
			return err
		}
		if c.Acknowledge != nil {
			if err := c.Acknowledge(offer); err != nil {
				return err
			}
		}
	}
}

func (c *Client) finish(ctx context.Context, conn *websocket.Conn, read readMessage, offer Offer, code int, logsRef string) error {
	body, err := json.Marshal(map[string]any{
		"type": "result", "job_id": offer.JobID, "dispatch_id": offer.DispatchID,
		"result": map[string]any{"exit_code": code, "logs_ref": logsRef},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, body); err != nil {
		return err
	}
	_, err = c.readAck(ctx, read, "result_ack", offer)
	return err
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

func (c *Client) readAck(ctx context.Context, read readMessage, want string, offer Offer) (centerprotocol.ExecutorFrame, error) {
	kind, data, err := read(ctx)
	if err != nil {
		return centerprotocol.ExecutorFrame{}, err
	}
	var frame centerprotocol.ExecutorFrame
	if kind == websocket.MessageText && json.Unmarshal(data, &frame) == nil &&
		frame.Type == "result_conflict" && want == "result_ack" && frame.JobID == offer.JobID && frame.DispatchID == offer.DispatchID {
		return centerprotocol.ExecutorFrame{}, ErrResultConflict
	}
	if kind != websocket.MessageText || json.Unmarshal(data, &frame) != nil || frame.Type != want || frame.JobID != offer.JobID || frame.DispatchID != offer.DispatchID {
		return centerprotocol.ExecutorFrame{}, fmt.Errorf("unexpected ack %s", data)
	}
	return frame, nil
}
