// Package wakequeue provides an in-process queue of agent wakeup hints.
package wakequeue

import (
	"context"
	"sync"

	"github.com/akzj/zeroloop"
)

type Queue struct {
	mu      sync.Mutex
	pending []zeroloop.AgentRef
	queued  map[zeroloop.AgentRef]bool
	ready   chan struct{}
}

var _ zeroloop.Wakeups = (*Queue)(nil)

func New() *Queue {
	return &Queue{
		queued: make(map[zeroloop.AgentRef]bool),
		ready:  make(chan struct{}, 1),
	}
}

func (q *Queue) Notify(ref zeroloop.AgentRef) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.queued[ref] {
		return
	}
	q.queued[ref] = true
	q.pending = append(q.pending, ref)
	q.signal()
}

func (q *Queue) Next(ctx context.Context) (zeroloop.AgentRef, error) {
	for {
		if err := ctx.Err(); err != nil {
			return zeroloop.AgentRef{}, err
		}
		q.mu.Lock()
		if len(q.pending) != 0 {
			ref := q.pending[0]
			q.pending[0] = zeroloop.AgentRef{}
			q.pending = q.pending[1:]
			delete(q.queued, ref)
			if len(q.pending) != 0 {
				q.signal()
			}
			q.mu.Unlock()
			return ref, nil
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return zeroloop.AgentRef{}, ctx.Err()
		case <-q.ready:
		}
	}
}

func (q *Queue) signal() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}
