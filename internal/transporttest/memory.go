// Package transporttest provides test channels and shared conformance tests.
package transporttest

import (
	"bytes"
	"context"
	"io"

	"github.com/akzj/zeroloop/pkg/transport"
)

// No HTTP, WebSocket, implicit retries or job identifiers in this channel.
type memoryChannel struct {
	in, out chan []byte
	closed  <-chan struct{}
	stop    context.CancelFunc
}

// MemoryPair returns a pair of unbuffered endpoints sharing a lifetime.
func MemoryPair(ctx context.Context) (transport.Channel, transport.Channel) {
	ctx, stop := context.WithCancel(ctx)
	a, b := make(chan []byte), make(chan []byte)
	return memoryChannel{a, b, ctx.Done(), stop}, memoryChannel{b, a, ctx.Done(), stop}
}

func (c memoryChannel) Send(ctx context.Context, data []byte) error {
	select {
	case <-c.closed:
		return io.ErrClosedPipe
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.closed:
		return io.ErrClosedPipe
	case c.out <- bytes.Clone(data):
		return nil
	}
}

func (c memoryChannel) Receive(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, io.EOF
	case b := <-c.in:
		return b, nil
	}
}

func (c memoryChannel) Close() error { c.stop(); return nil }
