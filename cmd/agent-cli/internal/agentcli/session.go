package agentcli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/akzj/zeroloop"
)

// Session drives a terminal through the engine and the host's job status.
type Session struct {
	Engine SessionEngine
	Jobs   Jobs
	Agent  zeroloop.AgentRef
	Log    io.Writer
}

func (s Session) Send(ctx context.Context, id, text string) error {
	payload, _ := json.Marshal(text)
	_, err := s.Engine.Post(ctx, s.Agent, zeroloop.Event{
		ID: id, Kind: zeroloop.UserMessage, Payload: payload,
	})
	return err
}

// Await returns once the agent is waiting and no Bash result is still on its
// way, or when the agent has been explicitly stopped.
func (s Session) Await(ctx context.Context) (zeroloop.Status, error) {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		before := s.Jobs.State()
		if before.Err != nil {
			return zeroloop.Status{}, before.Err
		}
		status, err := s.Engine.Status(ctx, s.Agent)
		if err != nil {
			return zeroloop.Status{}, err
		}
		if status.State == zeroloop.Stopped {
			if status.Failure != "" {
				return status, fmt.Errorf("agent stopped: %s", status.Failure)
			}
			return status, nil
		}
		after := s.Jobs.State()
		if after.Err != nil {
			return zeroloop.Status{}, after.Err
		}
		if status.State == zeroloop.Waiting && status.Pending == 0 && !status.ResumeRequested &&
			before.Active == 0 && after.Active == 0 && before.Revision == after.Revision {
			if status.Failure != "" {
				return status, fmt.Errorf("agent failed: %s", status.Failure)
			}
			return status, nil
		}
		select {
		case <-ctx.Done():
			return zeroloop.Status{}, ctx.Err()
		case <-ticker.C:
		}
	}
}
