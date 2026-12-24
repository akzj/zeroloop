package center

import (
	"context"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// The hub only queues wakeups. Readers authorize and reconcile their own state.
type eventHub struct {
	source    centerprotocol.AgentEventSource
	mu        sync.Mutex
	online    bool
	agents    map[string]map[string]wakeGroup
	executors map[string]wakeGroup
	reconcile chan struct{}
}

func newEventHub(source centerprotocol.AgentEventSource) *eventHub {
	return &eventHub{source: source, agents: make(map[string]map[string]wakeGroup), executors: make(map[string]wakeGroup), reconcile: make(chan struct{}, 1)}
}

type wakeGroup map[chan struct{}]struct{}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (g wakeGroup) wake() {
	for ch := range g {
		signal(ch)
	}
}

func (h *eventHub) subscribe(ref centerprotocol.ChatRef) (<-chan struct{}, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	group := h.agents[ref.WorkspaceID]
	if group == nil {
		group = make(map[string]wakeGroup)
		h.agents[ref.WorkspaceID] = group
	}
	ch := addWake(group, ref.AgentID)
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		removeWake(group, ref.AgentID, ch)
		if len(group) == 0 {
			delete(h.agents, ref.WorkspaceID)
		}
	}
}

func addWake(groups map[string]wakeGroup, id string) chan struct{} {
	if groups[id] == nil {
		groups[id] = make(wakeGroup)
	}
	ch := make(chan struct{}, 1)
	groups[id][ch] = struct{}{}
	return ch
}

func removeWake(groups map[string]wakeGroup, id string, ch chan struct{}) {
	delete(groups[id], ch)
	if len(groups[id]) == 0 {
		delete(groups, id)
	}
}

func (h *eventHub) subscribeExecutor(id string) (<-chan struct{}, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := addWake(h.executors, id)
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		removeWake(h.executors, id, ch)
	}
}

func (h *eventHub) notify(e event.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch e.Type {
	case event.JobAvailable:
		h.executors[e.ExecutorID].wake()
	case event.ChatReceiptUpdated:
		for _, g := range h.agents[e.WorkspaceID] {
			g.wake()
		}
	case event.ChatMessageCreated, event.ToolCallUpdated, event.JobStateChanged, event.JobOutputUpdated:
		h.agents[e.WorkspaceID][e.AgentID].wake()
	}
}

func (h *eventHub) connected(online bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.online = online
	signal(h.reconcile)
	for _, ws := range h.agents {
		for _, g := range ws {
			g.wake()
		}
	}
}

func (h *eventHub) interval() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.online {
		return 30 * time.Second
	}
	return time.Second
}

// reconcileJobs is independent of the stream so a failed subscription never
// stalls task discovery. Each pass starts at the beginning after an RPC error.
func (h *eventHub) reconcileJobs(ctx context.Context, store storeprotocol.ReadyExecutors, centerID string) {
	for ctx.Err() == nil {
		h.scanReady(ctx, store, centerID)
		h.mu.Lock()
		interval := time.Second
		if h.online {
			interval = 5 * time.Second
		}
		h.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-h.reconcile:
		case <-time.After(interval):
		}
	}
}

func (h *eventHub) scanReady(ctx context.Context, store storeprotocol.ReadyExecutors, centerID string) {
	q := storeprotocol.ReadyExecutorsRequest{CenterID: centerID}
	for ctx.Err() == nil {
		page, err := store.ListReadyExecutors(ctx, q)
		if err != nil {
			return
		}
		h.mu.Lock()
		for _, id := range page.IDs {
			h.executors[id].wake()
		}
		h.mu.Unlock()
		if page.Next <= q.After {
			return
		}
		q.After = page.Next
	}
}
