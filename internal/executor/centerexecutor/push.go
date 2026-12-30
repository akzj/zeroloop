package centerexecutor

import (
	"context"
	"errors"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/transport"
)

type readFrame func(context.Context) (centerprotocol.ExecutorFrame, error)

type dispatchMessage struct {
	frame     centerprotocol.ExecutorFrame
	cancelled <-chan struct{}
	err       error
}

type offerReader struct {
	messages chan dispatchMessage
	done     chan struct{}
}

// One reader routes cancellation while Execute runs or waits for its ACK.
// Closing the channel never implies that the active job was cancelled.
func newOfferReader(ctx context.Context, conn transport.Channel) *offerReader {
	p := &offerReader{messages: make(chan dispatchMessage, 1), done: make(chan struct{})}
	go func() {
		defer close(p.done)
		defer close(p.messages)
		var job, dispatch string
		var stop chan struct{}
		for {
			frame, err := centerprotocol.ReceiveExecutorFrame(ctx, conn)
			msg := dispatchMessage{frame: frame, err: err}
			if err == nil {
				switch frame.Type {
				case "offer":
					job, dispatch = frame.JobID, frame.DispatchID
					stop = make(chan struct{})
					msg.cancelled = stop
				case "cancel":
					if stop != nil && job == frame.JobID && dispatch == frame.DispatchID {
						close(stop)
						stop = nil
					}
					continue
				}
			}
			select {
			case p.messages <- msg:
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

func (p *offerReader) next(ctx context.Context) (dispatchMessage, error) {
	select {
	case <-ctx.Done():
		return dispatchMessage{}, ctx.Err()
	case msg, ok := <-p.messages:
		if !ok {
			return dispatchMessage{}, errors.New("executor channel closed")
		}
		return msg, msg.err
	}
}

func (p *offerReader) read(ctx context.Context) (centerprotocol.ExecutorFrame, error) {
	msg, err := p.next(ctx)
	return msg.frame, err
}
