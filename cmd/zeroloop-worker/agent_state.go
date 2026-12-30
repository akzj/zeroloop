package main

import (
	"context"

	"time"

	"github.com/akzj/zeroloop/protocol"
)

func observeAgentState(ctx context.Context, send func(context.Context, protocol.AgentStateChange) error) func(protocol.AgentStateChange) {
	type observation struct {
		update protocol.AgentStateChange
		at     time.Time
	}
	updates := make(chan observation, 32)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case sample := <-updates:
				if time.Since(sample.at) <= 2*time.Second {
					write, stop := context.WithTimeout(ctx, time.Second)
					_ = send(write, sample.update)
					stop()
				}
			}
		}
	}()
	return func(update protocol.AgentStateChange) {
		select {
		case updates <- observation{update: update, at: time.Now()}:
		default:
		}
	}
}
