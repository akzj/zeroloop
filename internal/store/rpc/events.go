package rpc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/event"
)

func RegisterEvents(m *http.ServeMux, bus *event.Bus) {
	m.Handle("GET /v1/events", Events(bus))
	bind(m, "event-stats", func(context.Context, struct{}) (event.Stats, error) { return bus.Stats(), nil })
}

// Events sends a blank line once subscribed and on each heartbeat. Closing
// the request releases the subscription, including on a failed write.
func Events(bus event.Subscriber) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ch := bus.Subscribe(r.Context())
		w.Header().Set("Content-Type", "application/x-ndjson")
		control := http.NewResponseController(w)
		enc := json.NewEncoder(w)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		var frame *event.Event
		for {
			if control.SetWriteDeadline(time.Now().Add(10*time.Second)) != nil {
				return
			}
			if frame == nil {
				if _, err := io.WriteString(w, "\n"); err != nil {
					return
				}
			} else if enc.Encode(frame) != nil {
				return
			}
			if control.Flush() != nil {
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-tick.C:
				frame = nil
			case e, ok := <-ch:
				if !ok {
					return
				}
				frame = &e
			}
		}
	}
}
