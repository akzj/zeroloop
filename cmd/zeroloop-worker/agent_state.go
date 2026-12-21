package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/protocol"
)

func observeAgentState(ctx context.Context, client *http.Client, origin string) func(protocol.AgentStateChange) {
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
					postAgentState(ctx, client, origin, sample.update)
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

func postAgentState(ctx context.Context, client *http.Client, origin string, update protocol.AgentStateChange) {
	body, err := json.Marshal(update)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/v1/agent-state", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if response, err := client.Do(req); err == nil {
		_ = response.Body.Close()
	}
}
