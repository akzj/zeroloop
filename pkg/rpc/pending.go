// Package rpc matches in-flight calls. A Pending belongs to one peer generation.
// Disconnect fails outstanding calls and never retries a business operation.
package rpc

import (
	"context"
	"errors"
	"sync"
)

var ErrBusy = errors.New("too many pending calls")
var ErrClosed = errors.New("RPC peer disconnected")

type Pending[T any] struct {
	mu     sync.Mutex
	next   uint64
	calls  map[uint64]chan T
	closed chan struct{}
	limit  int
}

func NewPending[T any](limit int) *Pending[T] {
	return &Pending[T]{limit: limit, calls: make(map[uint64]chan T), closed: make(chan struct{})}
}

func (p *Pending[T]) Call(ctx context.Context, send func(uint64) error) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	p.mu.Lock()
	if p.calls == nil {
		p.mu.Unlock()
		return zero, ErrClosed
	}
	if len(p.calls) >= p.limit {
		p.mu.Unlock()
		return zero, ErrBusy
	}
	p.next++
	id := p.next
	ch := make(chan T, 1)
	p.calls[id] = ch
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.calls, id); p.mu.Unlock() }()
	if err := send(id); err != nil {
		return zero, err
	}
	select {
	case result := <-ch:
		return result, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-p.closed:
		// A reply matched before disconnect still belongs to this caller.
		select {
		case result := <-ch:
			return result, nil
		default:
			return zero, ErrClosed
		}
	}
}

func (p *Pending[T]) Resolve(id uint64, v T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ch := p.calls[id]; ch != nil {
		delete(p.calls, id)
		ch <- v
	}
}

func (p *Pending[T]) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls != nil {
		p.calls = nil
		close(p.closed)
	}
}
