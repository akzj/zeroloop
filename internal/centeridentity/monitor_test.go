package centeridentity

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type batchLookup func(context.Context, []Node) ([]Binding, error)

func (f batchLookup) Bindings(ctx context.Context, ns []Node) ([]Binding, error) { return f(ctx, ns) }

func TestMonitorScale(t *testing.T) {
	calls, read := 0, 0
	var revoked Node
	m := NewMonitor(batchLookup(func(ctx context.Context, ns []Node) ([]Binding, error) {
		if len(ns) > MaxBatch {
			t.Fatalf("oversized batch %d", len(ns))
		}
		calls++
		read += len(ns)
		out := make([]Binding, len(ns))
		for i, n := range ns {
			out[i] = Binding{Node: n, Enabled: n != revoked, PublicKeyHash: [32]byte{1}}
		}
		return out, nil
	}))
	var stops []func()
	var invalid []<-chan struct{}
	issuer := new(Authenticator)
	for i := range 5000 {
		p := Principal{node: Node{Role: Executor, ID: fmt.Sprintf("node%d", i)}, issuer: issuer, hash: [32]byte{1}, notAfter: time.Now().Add(time.Hour)}
		ch, stop := m.Watch(p)
		stops = append(stops, stop)
		invalid = append(invalid, ch)
	}
	m.check(t.Context(), true)
	if calls != 10 || read != 5000 {
		t.Fatalf("batches=%d reads=%d", calls, read)
	}
	t.Logf("%d idle nodes, %d simulated batch RPCs per sweep", read, calls)
	revoked = Node{Role: Executor, ID: "node11"}
	m.Changed(revoked)
	m.Changed(revoked)
	m.check(t.Context(), false)
	if calls != 11 || read != 5001 {
		t.Fatalf("targeted calls=%d reads=%d", calls, read)
	}
	for i, ch := range invalid {
		select {
		case <-ch:
			if i != 11 {
				t.Fatalf("wrong disconnect %d", i)
			}
		default:
			if i == 11 {
				t.Fatal("revocation missed")
			}
		}
		stops[i]()
	}
	if len(m.active) > 0 {
		t.Fatal("leaked connections")
	}
}

func TestMonitorRejectsInvalidSnapshots(t *testing.T) {
	node := Node{Role: Worker, ID: "worker"}
	for _, test := range []struct {
		name    string
		result  []Binding
		err     error
		expired bool
	}{
		{"unavailable", nil, errors.New("down"), false},
		{"partial", nil, nil, false},
		{"mismatch", []Binding{{Node: node, Enabled: true, PublicKeyHash: [32]byte{2}}}, nil, false},
		{"wrong role", []Binding{{Node: Node{Role: Executor, ID: "worker"}, Enabled: true, PublicKeyHash: [32]byte{1}}}, nil, false},
		{"expired", []Binding{{Node: node, Enabled: true, PublicKeyHash: [32]byte{1}}}, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := NewMonitor(batchLookup(func(context.Context, []Node) ([]Binding, error) { return test.result, test.err }))
			p := Principal{issuer: new(Authenticator), node: node, hash: [32]byte{1}, notAfter: time.Now().Add(time.Hour)}
			if test.expired {
				p.notAfter = time.Now().Add(-time.Second)
			}
			ch, stop := m.Watch(p)
			defer stop()
			m.check(t.Context(), true)
			select {
			case <-ch:
			default:
				t.Fatal("invalid connection survived")
			}
		})
	}
}
