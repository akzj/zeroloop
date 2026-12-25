package center

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/storeclient"
)

type liveStats struct {
	StreamOnline      bool   `json:"stream_online"`
	StreamConnections uint64 `json:"stream_connections"`
	EventsReceived    uint64 `json:"events_received"`
	Executors         int    `json:"executor_connections"`
	Workers           int    `json:"worker_relays"`
	Chats             int    `json:"chat_streams"`
	Jobs              int    `json:"active_dispatches"`
}

func countWatches(groups map[string]wakeGroup) int {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	return total
}

func (h *eventHub) stats() liveStats {
	h.mu.Lock()
	defer h.mu.Unlock()
	stats := liveStats{StreamOnline: h.online, StreamConnections: h.connections, EventsReceived: h.received,
		Executors: countWatches(h.executors), Workers: countWatches(h.workers), Jobs: countWatches(h.cancellations)}
	for _, agents := range h.agents {
		stats.Chats += countWatches(agents)
	}
	return stats
}

func runtimeStatus(st *storeclient.Client, h *eventHub, centerID string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		var bus any
		if stats, err := st.EventStats(ctx); err == nil {
			bus = stats
		}
		var checks centeridentity.MonitorStats
		if h.monitor != nil {
			checks = h.monitor.Stats()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"center_id":   centerID,
			"center":      h.stats(),
			"store_rpc":   st.RPCStats(),
			"event_bus":   bus,
			"node_checks": checks,
		})
	}
}

func health(check func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if check != nil {
			ctx, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			if check(ctx) != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}
}
