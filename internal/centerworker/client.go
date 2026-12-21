package centerworker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/coder/websocket"
)

type Client struct {
	HTTP    *http.Client
	BaseURL string
	Post    func(context.Context, centerstore.InboxDelivery) error
}

func (c *Client) Run(ctx context.Context) error {
	if c.HTTP == nil || c.BaseURL == "" || c.Post == nil {
		return errors.New("incomplete worker client")
	}
	conn, _, err := websocket.Dial(ctx, c.BaseURL+Path, &websocket.DialOptions{
		HTTPClient: c.HTTP, Subprotocols: []string{Subprotocol},
	})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	if conn.Subprotocol() != Subprotocol {
		return errors.New("invalid worker protocol")
	}
	conn.SetReadLimit((64 << 10) * centerstore.MaxInboxBatch)
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var batch []centerstore.InboxDelivery
		if kind != websocket.MessageText || json.Unmarshal(data, &batch) != nil || !validBatch(batch) {
			return errors.New("invalid worker inbox batch")
		}
		ack := receipt{WorkspaceID: batch[0].WorkspaceID}
		// Bound the entire write pass instead of waiting for Agent execution.
		postCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		for _, msg := range batch {
			if err = c.Post(postCtx, msg); err != nil {
				break
			}
			ack.Through = msg.WorkspaceSeq
		}
		cancel()
		if ack.Through != 0 {
			raw, _ := json.Marshal(ack)
			writeCtx, cancel := context.WithTimeout(ctx, time.Second)
			writeErr := conn.Write(writeCtx, websocket.MessageText, raw)
			cancel()
			if writeErr != nil {
				return writeErr
			}
		}
		if err != nil {
			return err
		}
	}
}
