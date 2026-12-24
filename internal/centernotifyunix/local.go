package centernotifyunix

import (
	"sync"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

// localNotify is a development adapter. A full subscriber mailbox drops a hint
// without blocking the producer. It does not connect processes or persist hints.
type localNotify = bus[centerprotocol.DispatchHint]

type bus[T any] struct {
	buffer int
	mu     sync.Mutex
	subs   map[chan T]struct{}
}

func (n *bus[T]) Subscribe() (<-chan T, func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.subs == nil {
		n.subs = map[chan T]struct{}{}
	}
	ch := make(chan T, max(1, n.buffer))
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

func (n *bus[T]) Hint(hint T) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for ch := range n.subs {
		select {
		case ch <- hint:
		default:
		}
	}
}
