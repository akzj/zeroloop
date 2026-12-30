package centerexecutor

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/transport"
)

type readFrame func(context.Context) (centerprotocol.ExecutorFrame, error)
type parallelChannel struct {
	transport.Channel
	slots int
}

type serialWriter struct {
	transport.Channel
	mu sync.Mutex
}

func (w *serialWriter) Send(ctx context.Context, data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Channel.Send(ctx, data)
}

// The session reader owns routing. Only the corresponding dispatch can
// consume its result receipt or observe a cancellation.
type dispatch struct {
	received  time.Time
	file      bool
	reporting atomic.Bool
	stop      chan struct{}
	once      sync.Once
	ack       chan centerprotocol.ExecutorFrame
	done      chan struct{}
	err       error
}

func (d *dispatch) read(ctx context.Context) (centerprotocol.ExecutorFrame, error) {
	select {
	case <-ctx.Done():
		return centerprotocol.ExecutorFrame{}, ctx.Err()
	case ack := <-d.ack:
		return ack, nil
	}
}
