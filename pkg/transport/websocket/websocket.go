// Package websocket adapts text WebSocket messages to a transport channel.
package websocket

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/akzj/zeroloop/pkg/transport"
	"github.com/coder/websocket"
)

var ErrProtocol = errors.New("invalid websocket protocol or message type")

type channel struct{ socket *websocket.Conn }

func open(c *websocket.Conn, limit int64, protocols []string) (transport.Channel, string, error) {
	name := c.Subprotocol()
	if name == "" || !slices.Contains(protocols, name) {
		_ = c.Close(websocket.StatusProtocolError, "subprotocol required")
		return nil, "", ErrProtocol
	}
	c.SetReadLimit(limit)
	return channel{c}, name, nil
}

func Accept(w http.ResponseWriter, r *http.Request, limit int64, protocols ...string) (transport.Channel, string, error) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: protocols})
	if err != nil {
		return nil, "", err
	}
	return open(c, limit, protocols)
}

func Dial(ctx context.Context, httpClient *http.Client, url string, limit int64, protocols ...string) (transport.Channel, string, error) {
	c, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: httpClient, Subprotocols: protocols})
	if err != nil {
		if res != nil && res.StatusCode >= 400 && res.StatusCode < 500 {
			return nil, "", errors.Join(ErrProtocol, err)
		}
		return nil, "", err
	}
	return open(c, limit, protocols)
}

func (c channel) Send(ctx context.Context, b []byte) error {
	return c.socket.Write(ctx, websocket.MessageText, b)
}

func (c channel) Receive(ctx context.Context) ([]byte, error) {
	kind, b, err := c.socket.Read(ctx)
	if err == nil && kind != websocket.MessageText {
		return nil, ErrProtocol
	}
	return b, err
}

func (c channel) Close() error { return c.socket.CloseNow() }
