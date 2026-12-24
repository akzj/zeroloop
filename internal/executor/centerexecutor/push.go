package centerexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/coder/websocket"
)

type PushedOffer struct {
	Signed, Sealed json.RawMessage
	StartBy        time.Time
	Cancelled      <-chan struct{}
}

type readMessage func(context.Context) (websocket.MessageType, []byte, error)

type pushMessage struct {
	kind websocket.MessageType
	raw  []byte
	err  error
}

// pushReader is the only socket reader after recovery. Cancellation reaches
// the active task while the main loop executes it or waits for a result ACK.
type pushReader struct {
	close    context.CancelFunc
	messages chan pushMessage
	mu       sync.Mutex
	job      string
	dispatch string
	stop     chan struct{}
	stopped  bool
}

func newPushReader(ctx context.Context, ws *websocket.Conn) *pushReader {
	ctx, stopReading := context.WithCancel(ctx)
	p := &pushReader{close: stopReading, messages: make(chan pushMessage, 1)}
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
			case p.messages <- pushMessage{kind, raw, err}:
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

func (p *pushReader) read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case msg, ok := <-p.messages:
		if !ok {
			return 0, nil, errors.New("pushed dispatch connection closed")
		}
		return msg.kind, msg.raw, msg.err
	}
}

func (p *pushReader) cancellation(job, dispatch string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.job == job && p.dispatch == dispatch {
		return p.stop
	}
	return nil
}
