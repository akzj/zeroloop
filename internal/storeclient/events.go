package storeclient

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/retry"
)

// WatchEvents shares a single stream across the Center. Every transition
// triggers reconciliation because hints may be lost across connections.
func (c *Client) WatchEvents(ctx context.Context, connected func(bool), deliver func(event.Event)) {
	var backoff retry.Backoff
	for ctx.Err() == nil {
		c.streamEvents(ctx, func(up bool) {
			if up {
				backoff.Reset()
			}
			connected(up)
		}, deliver)
		if backoff.Wait(ctx) != nil {
			return
		}
	}
}

func (c *Client) streamEvents(parent context.Context, connected func(bool), deliver func(event.Event)) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/events", nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "application/x-ndjson")
	client := *c.http
	client.Timeout = 0
	watchdog := time.AfterFunc(12*time.Second, cancel)
	defer watchdog.Stop()
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	scan := bufio.NewScanner(resp.Body)
	scan.Buffer(make([]byte, 1024), 1024)
	if !scan.Scan() || len(scan.Bytes()) != 0 {
		return
	}
	watchdog.Reset(12 * time.Second)
	connected(true)
	defer connected(false)
	for scan.Scan() {
		watchdog.Reset(12 * time.Second)
		if len(scan.Bytes()) == 0 {
			continue
		}
		var e event.Event
		if json.Unmarshal(scan.Bytes(), &e) != nil {
			return
		}
		deliver(e)
	}
}
