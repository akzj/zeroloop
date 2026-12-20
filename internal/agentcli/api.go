// Package agentcli defines the host protocol for a local Bash agent.
package agentcli

import (
	"context"

	"github.com/akzj/zeroloop"
)

const BashTool = "run_bash"

type BashRequest struct {
	Command string `json:"command"`
}

type BashResult struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	ExitCode  *int   `json:"exit_code"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Executor runs one host-approved tool request and reports a terminal result.
type Executor interface {
	Execute(context.Context, BashRequest) BashResult
}

// Poster writes a result into the agent's mailbox.
type Poster interface {
	Post(context.Context, zeroloop.AgentRef, zeroloop.Event) (zeroloop.EventSeq, error)
}

// SessionEngine is the part of the engine used by the terminal.
type SessionEngine interface {
	Poster
	Status(context.Context, zeroloop.AgentRef) (zeroloop.Status, error)
	Stop(context.Context, zeroloop.AgentRef) error
	Resume(context.Context, zeroloop.AgentRef) error
}

type JobState struct {
	Active   int
	Revision uint64
	Err      error
}

type Jobs interface {
	State() JobState
}

// Recovery prepares results for tool calls interrupted by a previous session.
type Recovery interface {
	Recover(zeroloop.AgentRef, zeroloop.AgentRecord, []zeroloop.QueuedEvent) []zeroloop.Event
}
