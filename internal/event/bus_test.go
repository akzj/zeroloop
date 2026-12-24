package event

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestSlowSubscriberAndCancellation(t *testing.T) {
	b := NewBus()
	ctx, cancel := context.WithCancel(t.Context())
	slow := b.Subscribe(ctx)
	fast := b.Subscribe(t.Context())
	for i := 0; i < 300; i++ {
		e := Event{Type: JobAvailable, ExecutorID: "node"}
		b.Publish(e)
		select {
		case got := <-fast:
			if got != e {
				t.Fatal(got)
			}
		default:
			t.Fatal("healthy subscriber missed event")
		}
	}
	if b.Dropped() != 44 || len(slow) != 256 {
		t.Fatalf("buffer=%d dropped=%d", len(slow), b.Dropped())
	}
	cancel()
	timeout := time.After(time.Second)
	for {
		select {
		case _, ok := <-slow:
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("subscriber never closed")
		}
	}
}

func TestConcurrentSubscribers(t *testing.T) {
	b := NewBus()
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 50 {
				ctx, cancel := context.WithCancel(t.Context())
				ch := b.Subscribe(ctx)
				b.Publish(Event{Type: ChatReceiptUpdated, WorkspaceID: "ws"})
				cancel()
				for range ch {
				}
			}
		})
	}
	wg.Wait()
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.subscribers) != 0 {
		t.Fatal("leaked subscription")
	}
}
