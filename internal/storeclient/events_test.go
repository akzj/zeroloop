package storeclient

import (
	"context"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/event"
)

type heartbeatTransport struct{}

func (heartbeatTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	in, out := io.Pipe()
	go func() {
		defer out.Close()
		for range 4 {
			if _, err := io.WriteString(out, "\n"); err != nil {
				return
			}
			time.Sleep(5 * time.Second)
		}
		<-r.Context().Done()
	}()
	return &http.Response{StatusCode: 200, Body: in}, nil
}

func TestEventHeartbeatsExtendOnlyStreamDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		httpClient := &http.Client{Transport: heartbeatTransport{}, Timeout: 10 * time.Second}
		c := Client{base: "http://store", http: httpClient}
		start := time.Now()
		var states []bool
		c.streamEvents(context.Background(), func(up bool) { states = append(states, up) }, func(event.Event) { t.Error("heartbeat delivered as business event") })
		if elapsed := time.Since(start); elapsed != 27*time.Second || len(states) != 2 || !states[0] || states[1] || httpClient.Timeout != 10*time.Second {
			t.Fatalf("elapsed %v states %v timeout %v", elapsed, states, httpClient.Timeout)
		}
	})
}
