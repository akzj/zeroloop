package centeridentity

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

const MaxBatch = 512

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
	// Bound the entire sweep even if the Store stops responding.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for batch := range slices.Chunk(nodes, MaxBatch) {
		bindings, err := m.registry.Bindings(ctx, batch)
		now := time.Now()
		m.mu.Lock()
		for i, n := range batch {
			for _, w := range snapshot[n] {
				if _, ok := m.active[n][w]; !ok {
					continue
				}
				if err != nil || len(bindings) != len(batch) || !w.principal.matches(bindings[i], now) {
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
}
