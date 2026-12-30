package rpc

import (
	"context"
	"errors"
	"testing"
)

func TestPending(t *testing.T) {
	ctx := t.Context()
	p := NewPending[int](2)
	ids := make(chan uint64, 2)
	send := func(id uint64) error { ids <- id; return nil }
	results := make(chan int, 2)
	call := func() {
		v, err := p.Call(ctx, send)
		if err != nil {
			t.Error(err)
		}
		results <- v
	}
	go call()
	first := <-ids
	go call()
	second := <-ids
	if _, err := p.Call(ctx, send); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	p.Resolve(second, 2)
	p.Resolve(second, 3)
	if <-results != 2 {
		t.Fatal("out of order reply")
	}
	p.Resolve(first, 1)
	if <-results != 1 {
		t.Fatal("first reply")
	}
	canceled, cancel := context.WithCancel(ctx)
	if _, err := p.Call(canceled, func(id uint64) error { cancel(); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { _, err := p.Call(ctx, send); closed <- err }()
	late := <-ids
	p.Close()
	p.Resolve(late, 4)
	if err := <-closed; !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if _, err := p.Call(ctx, send); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
