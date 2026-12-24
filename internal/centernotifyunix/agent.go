package centernotifyunix

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

const agentPath = "/v1/agent-hints"

func validHint(h centerprotocol.AgentHint) bool {
	if !executorID.MatchString(h.WorkspaceID) {
		return false
	}
	switch h.Type {
	case centerprotocol.ReceiptUpdated:
		return h.AgentID == ""
	case centerprotocol.MessageCreated, centerprotocol.JobUpdated, centerprotocol.ToolUpdated:
		return executorID.MatchString(h.AgentID)
	}
	return false
}

func registerAgentHints(m *http.ServeMux) {
	b := &bus[centerprotocol.AgentHint]{buffer: 128}
	m.HandleFunc("POST "+agentPath, func(w http.ResponseWriter, r *http.Request) {
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512))
		d.DisallowUnknownFields()
		var h centerprotocol.AgentHint
		if d.Decode(&h) != nil || !validHint(h) || d.Decode(new(any)) != io.EOF {
			w.WriteHeader(400)
			return
		}
		b.Hint(h)
		w.WriteHeader(204)
	})
	m.HandleFunc("GET "+agentPath, func(w http.ResponseWriter, r *http.Request) {
		ch, stop := b.Subscribe()
		defer stop()
		w.Header().Set("Content-Type", "application/x-ndjson")
		control := http.NewResponseController(w)
		enc := json.NewEncoder(w)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		// An initial blank line signals that the subscription is active.
		var frame *centerprotocol.AgentHint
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
			case h := <-ch:
				frame = &h
			}
		}
	})
}

func (c *Client) PublishAgents(ctx context.Context, in <-chan centerprotocol.AgentHint) {
	for {
		select {
		case <-ctx.Done():
			return
		case h, ok := <-in:
			if !ok {
				return
			}
			c.post(ctx, agentPath, h)
		}
	}
}

// WatchAgents shares one stream per Center. Reconcile on every transition
// because changes during a disconnect may have been missed.
func (c *Client) WatchAgents(ctx context.Context, online func(bool), hint func(centerprotocol.AgentHint)) {
	for ctx.Err() == nil {
		c.streamAgents(ctx, online, hint)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (c *Client) streamAgents(parent context.Context, online func(bool), hint func(centerprotocol.AgentHint)) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+agentPath, nil)
	if err != nil {
		return
	}
	client := *c.http
	client.Timeout = 0
	watchdog := time.AfterFunc(12*time.Second, cancel)
	defer watchdog.Stop()
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return
	}
	scan := bufio.NewScanner(resp.Body)
	scan.Buffer(make([]byte, 1024), 1024)
	if !scan.Scan() || len(scan.Bytes()) != 0 {
		return
	}
	online(true)
	defer online(false)
	for scan.Scan() {
		watchdog.Reset(12 * time.Second)
		if len(scan.Bytes()) == 0 {
			continue
		}
		var h centerprotocol.AgentHint
		if json.Unmarshal(scan.Bytes(), &h) != nil || !validHint(h) {
			return
		}
		hint(h)
	}
}
