package center

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

func chatEvents(web *centeroidc.Web, hub *eventHub) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatSessionUser(web, w, r)
		if !ok {
			return
		}
		ref := centerprotocol.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
		cursor, received, err := chatEventCursor(r)
		if err != nil || !chatID.MatchString(ref.WorkspaceID) || !chatID.MatchString(ref.AgentID) {
			http.Error(w, "invalid event subscription", http.StatusBadRequest)
			return
		}

		q := centerprotocol.AgentEventsRequest{Owner: owner, Ref: ref, After: cursor, ReceivedThrough: received}
		control := http.NewResponseController(w)
		write := func(frame string) error {
			if err := control.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return err
			}
			defer control.SetWriteDeadline(time.Time{})
			if _, err := fmt.Fprint(w, frame); err != nil {
				return err
			}
			return control.Flush()
		}
		w.Header().Set("X-Accel-Buffering", "no")
		// Subscribe before the snapshot so a concurrent commit queues a refresh.
		wake, unsubscribe := hub.subscribe(ref)
		defer unsubscribe()
		heartbeat := time.NewTicker(6 * time.Second)
		defer heartbeat.Stop()
		opened := false
		open := func() {
			if !opened {
				w.Header().Set("Content-Type", "text/event-stream")
			}
		}

		for {
			events, err := hub.source.ReadAgentEvents(r.Context(), q)
			if errors.Is(err, centerprotocol.ErrAgentEventsCursor) {
				open()
				_ = write("event: reset\ndata: {}\n\n")
				return
			}
			if err != nil {
				if !opened && r.Context().Err() == nil {
					switch {
					case errors.Is(err, centerprotocol.ErrAgentEventsNotFound):
						http.NotFound(w, r)
					case errors.Is(err, centerprotocol.ErrAgentEventsInvalid):
						http.Error(w, "invalid event subscription", http.StatusBadRequest)
					default:
						http.Error(w, "agent events unavailable", http.StatusServiceUnavailable)
					}
				}
				return
			}
			// A session can expire while the source is waiting for a change.
			current, err := web.User(r)
			if err != nil || current != owner {
				open()
				_ = write("event: session-ended\ndata: {}\n\n")
				return
			}
			open()

			if events.Page != nil {
				next := events.Page.Next
				id := fmt.Sprintf("%d:%d", next, events.Page.ReceivedThrough)
				body, err := json.Marshal(events.Page)
				if err != nil || write("id: "+id+"\nevent: chat-page\ndata: "+string(body)+"\n\n") != nil {
					return
				}
				q.After, q.ReceivedThrough = &next, events.Page.ReceivedThrough
			}
			if events.Tools != nil {
				body, err := json.Marshal(events.Tools)
				if err != nil || write("event: tool-calls\ndata: "+string(body)+"\n\n") != nil {
					return
				}
				q.ToolsVersion = events.ToolsVersion
			}
			if events.Page == nil && events.Tools == nil && write(": heartbeat\n\n") != nil {
				return
			}
			opened = true
			if events.More {
				continue
			}
			refresh := time.After(hub.interval())
		waiting:
			for {
				select {
				case <-r.Context().Done():
					return
				case <-wake:
					break waiting
				case <-refresh:
					break waiting
				case <-heartbeat.C:
					current, err := web.User(r)
					if err != nil || current != owner {
						_ = write("event: session-ended\ndata: {}\n\n")
						return
					}
					if write(": heartbeat\n\n") != nil {
						return
					}
				}
			}
		}
	}
}

func chatEventCursor(r *http.Request) (*int, uint64, error) {
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(params) > 1 || len(params) == 1 && (len(params["after"]) != 1 || params.Get("after") == "") ||
		r.URL.ForceQuery && len(params) == 0 {
		return nil, 0, centerprotocol.ErrAgentEventsInvalid
	}
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = params.Get("after")
	}
	if raw == "" {
		return nil, 0, nil
	}
	a, b, ok := strings.Cut(raw, ":")
	after, afterErr := strconv.Atoi(a)
	received, receivedErr := strconv.ParseUint(b, 10, 64)
	if !ok || afterErr != nil || after < 0 || strconv.Itoa(after) != a ||
		receivedErr != nil || strconv.FormatUint(received, 10) != b {
		return nil, 0, centerprotocol.ErrAgentEventsInvalid
	}
	return &after, received, nil
}
