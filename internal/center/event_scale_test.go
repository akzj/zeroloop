package center

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type readyFixture struct{ calls int }

func (r *readyFixture) ListReadyExecutors(_ context.Context, q storeprotocol.ReadyExecutorsRequest) (storeprotocol.ReadyExecutorsPage, error) {
	r.calls++
	return storeprotocol.ReadyExecutorsPage{}, nil
}

func TestEventHubScale(t *testing.T) {
	const centers = 5
	const count = 5000
	const iterations = 100000
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	var hubs [centers]*eventHub
	for i := range hubs {
		hubs[i] = newEventHub(nil)
	}
	var stops []func()
	var jobs, chat []<-chan struct{}
	hints := make([]event.Event, 0, count*2)
	for i := range count {
		h := hubs[i%centers]
		id := fmt.Sprintf("node-%d", i)
		ch, stop := h.subscribeExecutor(id)
		stops = append(stops, stop)
		jobs = append(jobs, ch)
		hints = append(hints, event.Event{Type: event.JobAvailable, ExecutorID: id})
		ref := centerprotocol.ChatRef{WorkspaceID: "workspace", AgentID: id}
		for range 2 {
			ch, stop := h.subscribe(ref)
			stops = append(stops, stop)
			chat = append(chat, ch)
		}
		hints = append(hints, event.Event{Type: event.JobStateChanged, WorkspaceID: ref.WorkspaceID, AgentID: id})
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	fixture := new(readyFixture)
	for i, h := range hubs {
		h.scanReady(t.Context(), fixture, fmt.Sprint(i))
		h.notify(hints[0])
	}
	if fixture.calls != centers {
		t.Fatalf("idle calls=%d", fixture.calls)
	}
	for i, ch := range jobs {
		if (len(ch) == 1) != (i == 0) {
			t.Fatalf("wrong executor %d", i)
		}
	}
	<-jobs[0]
	start := time.Now()
	for i := range iterations {
		hint := hints[i%len(hints)]
		for _, h := range hubs {
			h.notify(hint)
		}
		idx := i % len(hints) / 2
		if i%2 == 0 {
			select {
			case <-jobs[idx]:
			default:
				t.Fatal("missing executor wake")
			}
		} else {
			// Leave the second tab unread to simulate a slow browser.
			select {
			case <-chat[idx*2]:
			default:
				t.Fatal("missing agent wake")
			}
		}
	}
	elapsed := time.Since(start)
	for _, h := range hubs {
		h.connected(false)
		h.connected(true)
	}
	for _, ch := range chat {
		if len(ch) != 1 {
			t.Fatal("resync or coalescing failed")
		}
	}
	for _, stop := range stops {
		stop()
	}
	for _, h := range hubs {
		if len(h.executors)+len(h.agents) != 0 {
			t.Fatal("subscription leak")
		}
	}
	t.Logf("5 hubs, 5000 executors, 10000 tabs, %.0f events/s, mean local fanout %v, heap delta %.2f MiB including fixtures, idle ready calls/pass %d", iterations/elapsed.Seconds(), elapsed/iterations, float64(int64(after.HeapAlloc)-int64(before.HeapAlloc))/(1<<20), fixture.calls)
}
