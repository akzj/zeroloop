package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"time"
)

const stateInterval = 150 * time.Millisecond

// stateFeed broadcasts only changed snapshots and forgets prior snapshots when
// there are no viewers. It is owned by the single state watcher goroutine.
type stateFeed map[string]json.RawMessage

func (f stateFeed) changed(topic string, value any) (json.RawMessage, bool) {
	raw, err := json.Marshal(value)
	if err != nil || bytes.Equal(f[topic], raw) {
		return nil, false
	}
	f[topic] = raw
	return raw, true
}

func (s *Server) watchState(ctx context.Context) {
	ticker := time.NewTicker(stateInterval)
	defer ticker.Stop()
	feed := make(stateFeed)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			connected := len(s.clients) != 0
			s.mu.Unlock()
			if !connected {
				clear(feed)
				continue
			}
			ref := s.App.Active()
			if status, err := s.App.AgentStatus(ctx, ref); err == nil && ref == s.App.Active() {
				if payload, ok := feed.changed("status", status); ok {
					s.broadcast(notifyMsg("status", payload))
				}
			}
			if payload, ok := feed.changed("agents", s.App.AgentCards(ctx)); ok {
				s.broadcast(notifyMsg("agents", payload))
			}
			if payload, ok := feed.changed("jobs", s.App.Host.ListJobs()); ok {
				s.broadcast(notifyMsg("jobs", payload))
			}
		}
	}
}
