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

var ErrResultConflict = errors.New("Executor result conflicts with committed dispatch")

// Client receives complete jobs over the Center Executor WebSocket.
type Client struct {
	// Stopping prevents accepting new work while an active result drains.
	Stopping <-chan struct{}
	HTTP     *http.Client
	BaseURL  string // https://loopback-or-private/host:port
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

func (c *Client) Run(ctx context.Context) error {
	return c.RunWithDrain(ctx, nil)
}

// RunWithDrain requests a dispatch boundary after the credential used for this
// connection changes. A legacy Center can continue until natural disconnect.
func (c *Client) RunWithDrain(ctx context.Context, changed <-chan struct{}) error {
	if c.HTTP == nil || c.BaseURL == "" || c.Verify == nil || c.Execute == nil {
		return errors.New("incomplete executor client")
	}
	if c.Replay == nil {
		c.Replay = centertask.NewMemoryReplay()
	}
	protocols := []string{centerprotocol.ExecutorSubprotocol}
	if changed != nil {
		protocols = []string{centerprotocol.ExecutorDrainSubprotocol, centerprotocol.ExecutorSubprotocol}
	}
	conn, _, err := websocket.Dial(ctx, c.BaseURL+centerprotocol.ExecutorPath, &websocket.DialOptions{
		HTTPClient: c.HTTP, Subprotocols: protocols,
	})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	supportsDrain := changed != nil && conn.Subprotocol() == centerprotocol.ExecutorDrainSubprotocol
	if !supportsDrain && conn.Subprotocol() != centerprotocol.ExecutorSubprotocol {
		return errors.New("Executor protocol mismatch")
	}
	conn.SetReadLimit(centerprotocol.ExecutorFrameLimit)
	if c.Recover != nil {
		if err := c.Recover(ctx, func(offer Offer, result centerprotocol.Result) error {
			return c.finish(ctx, conn, conn.Read, offer, result)
		}); err != nil {
			return err
		}
	}
	select {
	case <-c.Stopping:
		return nil
	default:
	}
	if err := c.write(ctx, conn, map[string]string{"type": "ready"}); err != nil {
		return err
	}
	received := newOfferReader(ctx, conn)
	defer received.close()
	read := received.read
	draining := make(chan struct{})
	if supportsDrain {
		drainCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-drainCtx.Done():
			case <-changed:
				close(draining)
				if err := c.write(drainCtx, conn, map[string]string{"type": "drain"}); err != nil {
					_ = conn.CloseNow()
				}
			}
		}()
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
		if json.Unmarshal(data, &frame) != nil {
			return errors.New("invalid Executor frame")
		}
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
			Sealed: frame.Sealed, StartBy: *frame.StartBy, Cancelled: received.cancellation(frame.JobID, frame.DispatchID),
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
		if err := c.write(ctx, conn, map[string]string{"type": "received", "job_id": offer.JobID, "dispatch_id": offer.DispatchID}); err != nil {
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
					if err := c.write(ctx, conn, map[string]string{"type": "heartbeat", "job_id": offer.JobID, "dispatch_id": offer.DispatchID}); err != nil {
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

func (c *Client) finish(ctx context.Context, conn *websocket.Conn, read readMessage, offer Offer, result centerprotocol.Result) error {
	body, err := json.Marshal(map[string]any{
		"type": "result", "job_id": offer.JobID, "dispatch_id": offer.DispatchID,
		"result": result,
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
