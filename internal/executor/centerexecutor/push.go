package centerexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/coder/websocket"
)

type readMessage func(context.Context) (websocket.MessageType, []byte, error)

type offerMessage struct {
	kind websocket.MessageType
	raw  []byte
	err  error
}

// offerReader is the only socket reader after recovery. Cancellation reaches
// the active task while the main loop executes it or waits for a result ACK.
type offerReader struct {
	close    context.CancelFunc
	messages chan offerMessage
	mu       sync.Mutex
	job      string
	dispatch string
	stop     chan struct{}
	stopped  bool
}

func newOfferReader(ctx context.Context, ws *websocket.Conn) *offerReader {
	ctx, stopReading := context.WithCancel(ctx)
	p := &offerReader{close: stopReading, messages: make(chan offerMessage, 1)}
	go func() {
		defer close(p.messages)
		for {
			kind, raw, err := ws.Read(ctx)
			if err == nil && kind == websocket.MessageText {
				var frame centerprotocol.ExecutorFrame
				if json.Unmarshal(raw, &frame) == nil {
					switch frame.Type {
					case "offer":
						p.mu.Lock()
						p.job, p.dispatch = frame.JobID, frame.DispatchID
						p.stop, p.stopped = make(chan struct{}), false
						p.mu.Unlock()
					case "cancel":
						p.mu.Lock()
						if p.job == frame.JobID && p.dispatch == frame.DispatchID && p.stop != nil && !p.stopped {
							close(p.stop)
							p.stopped = true
						}
						p.mu.Unlock()
						continue
					}
				}
			}
			select {
			case p.messages <- offerMessage{kind, raw, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (p *offerReader) read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case msg, ok := <-p.messages:
		if !ok {
			return 0, nil, errors.New("Executor dispatch connection closed")
		}
		return msg.kind, msg.raw, msg.err
	}
}

func (p *offerReader) cancellation(job, dispatch string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.job == job && p.dispatch == dispatch {
		return p.stop
	}
	return nil
}
