package centerprotocol

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func TestOutboxOnlyEnqueuesAndBackpressures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		q, err := NewOutbox[int](1)
		if err != nil {
			t.Fatal(err)
		}
		if err := q.Send(ctx, 1); err != nil {
			t.Fatal(err)
		} // No adapter is consuming yet.
		second := make(chan error, 1)
		go func() { second <- q.Send(ctx, 2) }()
		synctest.Wait()
		select {
		case err := <-second:
			t.Fatalf("send should wait when full: %v", err)
		default:
		}
		if got, err := q.Take(ctx); got != 1 || err != nil {
			t.Fatalf("first = %v, %v", got, err)
		}
		if err := <-second; err != nil {
			t.Fatal(err)
		}
		if got, err := q.Take(ctx); got != 2 || err != nil {
			t.Fatalf("second = %v, %v", got, err)
		}
	})
}

func TestOutboxCancellationAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		q, err := NewOutbox[int](1)
		if err != nil {
			t.Fatal(err)
		}
		if err := q.Send(ctx, 1); err != nil {
			t.Fatal(err)
		}
		cancelCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		pending := make(chan error, 1)
		go func() { pending <- q.Send(cancelCtx, 2) }()
		synctest.Wait()
		cancel()
		if err := <-pending; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled send error = %v", err)
		}
		go func() { pending <- q.Send(ctx, 3) }()
		synctest.Wait()
		if err := q.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-pending; !errors.Is(err, ErrClosed) {
			t.Fatalf("closed send error = %v", err)
		}
		if _, err := q.Take(ctx); !errors.Is(err, ErrClosed) {
			t.Fatalf("close should discard buffered message: %v", err)
		}
		empty, err := NewOutbox[int](1)
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, err := empty.Take(ctx); pending <- err }()
		synctest.Wait()
		if err := empty.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-pending; !errors.Is(err, ErrClosed) {
			t.Fatalf("closed take error = %v", err)
		}
	})
}
