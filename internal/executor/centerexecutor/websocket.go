package centerexecutor

import (
	"context"
	"errors"
	"net/http"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/transport"
	"github.com/akzj/zeroloop/pkg/transport/websocket"
)

// WebSocketDialer binds the transport-specific endpoint and negotiates
// optional graceful drain without exposing subprotocol names to the session.
func WebSocketDialer(client *http.Client, origin string) Dialer {
	return func(ctx context.Context, requestDrain bool) (transport.Channel, bool, error) {
		if client == nil || origin == "" {
			return nil, false, errors.New("incomplete executor endpoint")
		}
		protocols := []string{centerprotocol.ExecutorParallelSubprotocol, centerprotocol.ExecutorParallelV2, centerprotocol.ExecutorParallelV1, centerprotocol.ExecutorSubprotocol}
		if requestDrain {
			protocols = []string{centerprotocol.ExecutorParallelSubprotocol, centerprotocol.ExecutorParallelV2, centerprotocol.ExecutorParallelV1, centerprotocol.ExecutorDrainSubprotocol, centerprotocol.ExecutorSubprotocol}
		}
		ch, name, err := websocket.Dial(ctx, client, origin+centerprotocol.ExecutorPath, centerprotocol.ExecutorFrameLimit, protocols...)
		if slots := centerprotocol.ExecutorCapacity(name); err == nil && slots > 1 {
			return parallelChannel{ch, slots}, true, nil
		}
		return ch, name == centerprotocol.ExecutorDrainSubprotocol, err
	}
}
