// Package centerschedule coordinates local connections using authoritative Store state.
package centerschedule

import "sync"

// Hint is not an event or a permission. Subscribers must query Store, and
// scheduled reconciliation must still run if every hint is dropped.
type Hint struct{ ExecutorID string }

type Notifier interface {
	Hint(Hint)
}

// LocalNotify is a development adapter. A full subscriber mailbox drops a hint
// without blocking the producer. It does not connect processes or persist hints.
type LocalNotify struct {
	mu   sync.Mutex
	subs map[chan Hint]struct{}
}

func (n *LocalNotify) Subscribe() (<-chan Hint, func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.subs == nil {
		n.subs = map[chan Hint]struct{}{}
	}
	ch := make(chan Hint, 1)
	n.subs[ch] = struct{}{}
	return ch, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		if _, ok := n.subs[ch]; ok {
			delete(n.subs, ch)
			close(ch)
		}
	}
}

func (n *LocalNotify) Hint(hint Hint) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for ch := range n.subs {
		select {
		case ch <- hint:
		default:
		}
	}
}
