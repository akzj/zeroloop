package centeridentity

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"
)

const MaxBatch = 512

type MonitorStats struct {
	Batches     uint64 `json:"batches"`
	MaxMicros   int64  `json:"max_us"`
	Unavailable uint64 `json:"unavailable_disconnects"`
	Invalid     uint64 `json:"invalid_disconnects"`
}

func (m *Monitor) Stats() MonitorStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stats
}

// BatchRegistry returns authoritative bindings in request order.
type BatchRegistry interface {
	Bindings(context.Context, []Node) ([]Binding, error)
}

type watch struct {
	principal Principal
	invalid   chan struct{}
}

// Monitor batches periodic checks only. Each ingress and egress still
// authenticates against the registry, independently of the monitor.
type Monitor struct {
	mu       sync.Mutex
	stats    MonitorStats
	active   map[Node]map[*watch]struct{}
	dirty    map[Node]bool
	wake     chan struct{}
	registry BatchRegistry
}

func NewMonitor(r BatchRegistry) *Monitor {
	return &Monitor{registry: r, active: make(map[Node]map[*watch]struct{}), dirty: make(map[Node]bool), wake: make(chan struct{}, 1)}
}

func (m *Monitor) Watch(p Principal) (<-chan struct{}, func()) {
	w := &watch{p, make(chan struct{})}
	m.mu.Lock()
	if m.active[p.node] == nil {
		m.active[p.node] = make(map[*watch]struct{})
	}
	m.active[p.node][w] = struct{}{}
	m.mu.Unlock()
	return w.invalid, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.active[p.node], w)
		if len(m.active[p.node]) == 0 {
			delete(m.active, p.node)
			delete(m.dirty, p.node)
		}
	}
}

func (m *Monitor) Changed(n Node) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.active[n]) == 0 {
		return
	}
	m.dirty[n] = true
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Monitor) Run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			m.check(ctx, true)
		case <-m.wake:
			m.check(ctx, false)
		}
	}
}

func (m *Monitor) check(ctx context.Context, all bool) {
	m.mu.Lock()
	var nodes []Node
	snapshot := make(map[Node][]*watch)
	keys := maps.Keys(m.dirty)
	if all {
		keys = maps.Keys(m.active)
	}
	for n := range keys {
		for w := range m.active[n] {
			snapshot[n] = append(snapshot[n], w)
		}
		if len(snapshot[n]) > 0 {
			nodes = append(nodes, n)
		}
	}
	clear(m.dirty)
	m.mu.Unlock()
	// Limit concurrent RPCs. Queue time must not consume another batch's
	// timeout. No principal is authorized on the strength of a cached sweep.
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	defer wg.Wait()
	for batch := range slices.Chunk(nodes, MaxBatch) {
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-slots }()
			m.checkBatch(ctx, batch, snapshot)
		})
	}
}

func (m *Monitor) checkBatch(ctx context.Context, batch []Node, snapshot map[Node][]*watch) {
	start := time.Now()
	var bindings []Binding
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		call, cancel := context.WithTimeout(ctx, time.Second)
		bindings, err = m.registry.Bindings(call, batch)
		cancel()
		if err == nil || ctx.Err() != nil || errors.Is(err, ErrDenied) {
			break
		}
		if attempt == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	m.mu.Lock()
	m.stats.Batches++
	m.stats.MaxMicros = max(m.stats.MaxMicros, time.Since(start).Microseconds())
	for i, n := range batch {
		for _, w := range snapshot[n] {
			if _, ok := m.active[n][w]; !ok {
				continue
			}
			if err != nil || len(bindings) != len(batch) || !w.principal.matches(bindings[i], now) {
				if err != nil || len(bindings) != len(batch) {
					m.stats.Unavailable++
				} else {
					m.stats.Invalid++
				}
				delete(m.active[n], w)
				close(w.invalid)
			}
		}
		if len(m.active[n]) == 0 {
			delete(m.active, n)
		}
	}
	m.mu.Unlock()
}
