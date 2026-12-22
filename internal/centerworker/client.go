package centerworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/protocol"
	"github.com/coder/websocket"
)

type Client struct {
	HTTP           *http.Client
	BaseURL        string
	Post           func(context.Context, centerprotocol.InboxDelivery) error
	InspectContext func(context.Context, protocol.WorkspaceID, []protocol.AgentID) []protocol.AgentContext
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
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if conn.Subprotocol() != Subprotocol {
		return errors.New("invalid worker protocol")
	}
	conn.SetReadLimit((64 << 10) * centerprotocol.MaxInboxBatch)
	requests := make(chan contextRequest, 8)
	go c.serveContext(ctx, conn, requests)
	for {
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		data = bytes.TrimSpace(data)
		if kind != websocket.MessageText || len(data) == 0 {
			return errors.New("invalid worker frame")
		}
		if data[0] == '{' {
			var query contextRequest
			if json.Unmarshal(data, &query) != nil || query.RequestID == 0 || query.Workspace == "" || len(query.Agents) == 0 || len(query.Agents) > MaxContextAgents {
				return errors.New("invalid worker context request")
			}
			select {
			case requests <- query:
			default:
			}
			continue
		}
		var batch []centerprotocol.InboxDelivery
		if json.Unmarshal(data, &batch) != nil || !validBatch(batch) {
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
