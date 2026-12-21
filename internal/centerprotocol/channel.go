// Package centerprotocol defines contracts independent of encoding and transport.
package centerprotocol

import (
	"context"
	"errors"
	"sync"
)

var ErrClosed = errors.New("center protocol channel closed")

// Channel is the application-facing side of a bidirectional connection.
// Send only enqueues; it does not acknowledge remote receipt or processing.
type Channel[Out, In any] interface {
	Send(context.Context, Out) error
	Receive(context.Context) (In, error)
	Close() error
}

// Outbox is a bounded, local transport outbox. The adapter consumes messages
// using Take. No goroutines are started by the outbox. Ownership of any mutable
// data referenced by a message transfers to the outbox on successful Send.
type Outbox[T any] struct {
	mu      sync.Mutex
	queue   chan T
	changed chan struct{}
	closed  bool
}

func NewOutbox[T any](capacity int) (*Outbox[T], error) {
	if capacity <= 0 {
		return nil, errors.New("outbox capacity must be positive")
	}
	return &Outbox[T]{queue: make(chan T, capacity), changed: make(chan struct{})}, nil
}

func (b *Outbox[T]) Send(ctx context.Context, msg T) error {
	for {
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return ErrClosed
		}
		if err := ctx.Err(); err != nil {
			b.mu.Unlock()
			return err
		}
		select {
		case b.queue <- msg:
			b.signal()
			b.mu.Unlock()
			return nil
		default:
			changed := b.changed
			b.mu.Unlock()
			select {
			case <-changed:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func (b *Outbox[T]) Take(ctx context.Context) (T, error) {
	var zero T
	for {
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return zero, ErrClosed
		}
		if err := ctx.Err(); err != nil {
			b.mu.Unlock()
			return zero, err
		}
		select {
		case msg := <-b.queue:
			b.signal()
			b.mu.Unlock()
			return msg, nil
		default:
			changed := b.changed
			b.mu.Unlock()
			select {
			case <-changed:
			case <-ctx.Done():
				return zero, ctx.Err()
			}
		}
	}
}

// Close wakes waiters and discards queued messages. It never implies delivery.
// It does not cancel writes that the adapter has already taken responsibility for.
func (b *Outbox[T]) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.closed = true
		close(b.changed)
		for len(b.queue) > 0 {
			<-b.queue
		}
	}
	return nil
}

// signal is called with mu held before closure.
func (b *Outbox[T]) signal() {
	close(b.changed)
	b.changed = make(chan struct{})
}
