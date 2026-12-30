package storeclient

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// RPC names are constants from the typed client, never caller-supplied IDs.
type RPCStats struct {
	Calls       uint64 `json:"calls"`
	Errors      uint64 `json:"errors"`
	NotFound    uint64 `json:"not_found"`
	TotalMicros int64  `json:"total_us"`
	MaxMicros   int64  `json:"max_us"`
}

type rpcMetrics struct {
	sync.Mutex
	ops map[string]RPCStats
}

func (m *rpcMetrics) observe(op string, elapsed time.Duration, err error) {
	m.Lock()
	defer m.Unlock()
	if m.ops == nil {
		m.ops = make(map[string]RPCStats)
	}
	sample := m.ops[op]
	sample.Calls++
	if errors.Is(err, storeprotocol.ErrNotFound) {
		sample.NotFound++
	} else if err != nil {
		sample.Errors++
	}
	sample.TotalMicros += elapsed.Microseconds()
	sample.MaxMicros = max(sample.MaxMicros, elapsed.Microseconds())
	m.ops[op] = sample
}

func (c *Client) RPCStats() map[string]RPCStats {
	c.metrics.Lock()
	defer c.metrics.Unlock()
	out := make(map[string]RPCStats, len(c.metrics.ops))
	for op, s := range c.metrics.ops {
		out[op] = s
	}
	return out
}

func (c *Client) EventStats(ctx context.Context) (event.Stats, error) {
	return call[event.Stats](ctx, c, "event-stats", struct{}{})
}

func (c *Client) Ready(ctx context.Context) error {
	_, err := call[struct{}](ctx, c, "ready", struct{}{})
	return err
}

type requestElapsedKey struct{}

// TraceElapsed scopes cumulative Store round trips to a single parent request.
func TraceElapsed(ctx context.Context) (context.Context, func() time.Duration) {
	var total atomic.Int64
	return context.WithValue(ctx, requestElapsedKey{}, &total), func() time.Duration { return time.Duration(total.Load()) }
}
