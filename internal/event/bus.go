package event

import (
	"context"
	"sync"
	"sync/atomic"
)

type Bus struct {
	mu          sync.RWMutex
	subscribers map[chan Event]struct{}
	dropped     atomic.Uint64
	published   atomic.Uint64
}

func NewBus() *Bus { return &Bus{subscribers: make(map[chan Event]struct{})} }

func (b *Bus) Publish(e Event) {
	b.published.Add(1)
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.subscribers {
		select {
		case ch <- e:
		default:
			b.dropped.Add(1)
		}
	}
}

func (b *Bus) Dropped() uint64 { return b.dropped.Load() }

type Stats struct {
	Published   uint64 `json:"published"`
	Dropped     uint64 `json:"dropped"`
	Subscribers int    `json:"subscribers"`
}

func (b *Bus) Stats() Stats {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return Stats{Published: b.published.Load(), Dropped: b.dropped.Load(), Subscribers: len(b.subscribers)}
}

func (b *Bus) Subscribe(ctx context.Context) <-chan Event {
	ch := make(chan Event, 256)
	b.mu.Lock()
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()
	context.AfterFunc(ctx, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.subscribers, ch)
		close(ch)
	})
	return ch
}
