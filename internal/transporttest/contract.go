package transporttest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/akzj/zeroloop/pkg/transport"
)

// Contract checks channel semantics without assuming that Send is buffered.
func Contract(t *testing.T, pair func(*testing.T) (transport.Channel, transport.Channel)) {
	run := func(name string, check func(*testing.T, context.Context, transport.Channel, transport.Channel)) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			a, b := pair(t)
			defer a.Close()
			defer b.Close()
			check(t, ctx, a, b)
		})
	}
	run("boundaries", func(t *testing.T, ctx context.Context, a, b transport.Channel) {
		done := make(chan error, 1)
		want := []string{"中文🙂", "", "third"}
		go func() {
			for _, v := range want {
				data := []byte(v)
				if err := a.Send(ctx, data); err != nil {
					done <- err
					return
				}
				clear(data)
			}
			done <- nil
		}()
		var got [][]byte
		for range want {
			v, err := b.Receive(ctx)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, v)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		for i, v := range got {
			if string(v) != want[i] {
				t.Fatalf("message %d: %q", i, v)
			}
		}
	})
	run("writers", func(t *testing.T, ctx context.Context, a, b transport.Channel) {
		const n = 32
		done := make(chan error, n)
		left := map[string]bool{}
		for i := range n {
			v := fmt.Sprint(i)
			left[v] = true
			go func() { done <- a.Send(ctx, []byte(v)) }()
		}
		for range n {
			v, err := b.Receive(ctx)
			if err != nil || !left[string(v)] {
				t.Fatal(string(v), err)
			}
			delete(left, string(v))
		}
		for range n {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	})
	for _, op := range []string{"receive", "send"} {
		for _, how := range []string{"close", "cancel"} {
			run(op+"-"+how, func(t *testing.T, ctx context.Context, a, b transport.Channel) {
				ioctx, cancel := context.WithCancel(ctx)
				defer cancel()
				started := make(chan struct{})
				done := make(chan error, 1)
				go func() {
					close(started)
					if op == "receive" {
						_, err := a.Receive(ioctx)
						done <- err
						return
					}
					data := make([]byte, 65536)
					for {
						if err := a.Send(ioctx, data); err != nil {
							done <- err
							return
						}
					}
				}()
				<-started
				select {
				case err := <-done:
					t.Fatalf("unexpected early return: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
				if how == "close" {
					a.Close()
					a.Close()
				} else {
					cancel()
				}
				select {
				case err := <-done:
					if err == nil || ctx.Err() != nil {
						t.Fatalf("%s: %v", how, err)
					}
				case <-time.After(time.Second):
					t.Fatal("blocked I/O did not exit")
				}
			})
		}
	}
}
