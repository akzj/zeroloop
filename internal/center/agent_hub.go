package center

import (
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

// agentHub holds only local wakeups. Each reader independently authorizes
// its query and resumes from its own cursor.
type agentHub struct {
	source      centerprotocol.AgentEventSource
	mu          sync.Mutex
	online      bool
	subscribers map[string]map[chan struct{}]string
}

func (h *agentHub) subscribe(ref centerprotocol.ChatRef) (<-chan struct{}, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subscribers == nil {
		h.subscribers = make(map[string]map[chan struct{}]string)
	}
	group := h.subscribers[ref.WorkspaceID]
	if group == nil {
		group = make(map[chan struct{}]string)
		h.subscribers[ref.WorkspaceID] = group
	}
	ch := make(chan struct{}, 1)
	group[ch] = ref.AgentID
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(group, ch)
		if len(group) == 0 {
			delete(h.subscribers, ref.WorkspaceID)
		}
	}
}

func wakeAgents(group map[chan struct{}]string, agent string) {
	for ch, id := range group {
		if agent == "" || id == agent {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

func (h *agentHub) notify(event centerprotocol.AgentHint) {
	h.mu.Lock()
	defer h.mu.Unlock()
	wakeAgents(h.subscribers[event.WorkspaceID], event.AgentID)
}

func (h *agentHub) connected(online bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.online = online
	for _, group := range h.subscribers {
		wakeAgents(group, "")
	}
}

func (h *agentHub) interval() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.online {
		return 30 * time.Second
	}
	return time.Second
}
