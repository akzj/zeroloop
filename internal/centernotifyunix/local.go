package centernotifyunix

import (
	"sync"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

// localNotify is a development adapter. A full subscriber mailbox drops a hint
// without blocking the producer. It does not connect processes or persist hints.
type localNotify struct {
	mu   sync.Mutex
	subs map[chan centerprotocol.DispatchHint]struct{}
}

func (n *localNotify) Subscribe() (<-chan centerprotocol.DispatchHint, func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.subs == nil {
		n.subs = map[chan centerprotocol.DispatchHint]struct{}{}
	}
	ch := make(chan centerprotocol.DispatchHint, 1)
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

func (n *localNotify) Hint(hint centerprotocol.DispatchHint) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for ch := range n.subs {
		select {
		case ch <- hint:
		default:
		}
	}
}
