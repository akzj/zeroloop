// Package transport carries opaque messages. A channel has one reader,
// concurrent writers, and no replay or application state.
package transport

import "context"

// Channel preserves message boundaries. Send must finish using its input
// before returning. Receive transfers ownership of one complete message.
// Close unblocks outstanding I/O and may race with Send and Receive.
type Channel interface {
	Send(context.Context, []byte) error
	Receive(context.Context) ([]byte, error)
	Close() error
}
