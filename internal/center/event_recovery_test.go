package center

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/rpc"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Cut only the live event request. The normal RPCs use the same listener
// throughout the outage and must still authorize and deliver the pending job.
func TestEventOutagePreservesDispatch(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "zl-ev-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "store.sock")
	bus := event.NewBus()
	s, err := store.OpenJSONWithEvents(filepath.Join(dir, "store.json"), bus)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := rpc.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	var offline atomic.Bool
	var streams, claims atomic.Int32
	cut := make(chan struct{})
	firstClaim := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/events", func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		if streams.Add(1) == 1 {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			go func() {
				select {
				case <-ctx.Done():
				case <-cut:
					cancel()
				}
			}()
			r = r.WithContext(ctx)
		}
		rpc.Events(bus)(w, r)
	})
	api := rpc.Handler(s)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/prepare-dispatch" {
			if claims.Add(1) == 1 {
				defer close(firstClaim)
			}
		}
		api.ServeHTTP(w, r)
	})
	server := &http.Server{Handler: rpc.RuntimeHandler(mux)}
	go server.Serve(listener)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	client := storeclient.NewClient(path)
	defer client.CloseIdleConnections()
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	auth := storetest.Grant(t, s, "node")
	sched := centerschedule.Scheduler{CenterID: "a", Store: client}
	c, err := sched.Attach(ctx, "node")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	hub := newEventHub(client)
	wake, stop := hub.subscribeExecutor("node")
	defer stop()
	states := make(chan bool, 8)
	go client.WatchEvents(ctx, func(up bool) { hub.connected(up); states <- up }, hub.notify)
	go hub.reconcileJobs(ctx, client, "a")
	expect := func(want bool) {
		t.Helper()
		select {
		case up := <-states:
			if up != want {
				t.Fatalf("online=%v", up)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	expect(true)
	offer := make(chan centerprotocol.ExecutorFrame, 1)
	done := make(chan error, 1)
	go func() {
		done <- c.SendNext(ctx, wake, func(f centerprotocol.ExecutorFrame) error { offer <- f; return nil })
	}()
	select {
	case <-firstClaim:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	offline.Store(true)
	close(cut)
	expect(false)

	q := storetest.Submission(storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "opaque", Authorization: auth})
	if _, err := client.SubmitSealedJob(ctx, q); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := <-offer; got.JobID != "job" || claims.Load() != 2 {
		t.Fatalf("offer=%s claims=%d", got.JobID, claims.Load())
	}
	offline.Store(false)
	expect(true)
	if streams.Load() != 2 {
		t.Fatal("unexpected number of live streams")
	}
	for range 3 {
		hub.notify(event.Event{Type: event.JobAvailable, ExecutorID: "node"})
	}
	wait, end := context.WithTimeout(ctx, 100*time.Millisecond)
	defer end()
	err = c.SendNext(wait, wake, func(centerprotocol.ExecutorFrame) error { t.Error("repeated offer"); return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
