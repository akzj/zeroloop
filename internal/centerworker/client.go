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
	conn.SetReadLimit(64 << 10)
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var msg centerstore.InboxDelivery
		if kind != websocket.MessageText || json.Unmarshal(data, &msg) != nil || msg.Event.ID == "" {
			return errors.New("invalid worker inbox delivery")
		}
		// Post returns after durable admission, even when every runner is busy.
		postCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		err = c.Post(postCtx, msg)
		cancel()
		raw, _ := json.Marshal(receipt{ID: msg.Event.ID, Stored: err == nil})
		writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		writeErr := conn.Write(writeCtx, websocket.MessageText, raw)
		cancel()
		if writeErr != nil {
			return writeErr
		}
		if err != nil {
			return err
		}
	}
}
