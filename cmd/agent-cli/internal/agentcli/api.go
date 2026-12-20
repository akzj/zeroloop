// Package agentcli defines the host protocol for a local Bash agent.
package agentcli

import (
	"context"
	"io"
	"time"

	"github.com/akzj/zeroloop"
)

const (
	BashTool     = "run_bash"
	ListJobsTool = "list_jobs"
	ReadJobTool  = "read_job"
	SendToTool   = "send_to"

	// UserID is the send_to target for the human user surface (CLI/WebUI).
	UserID = "user"
)

// SendToRequest routes a text message to the user or another agent.
type SendToRequest struct {
	// To is "user" for the human, or an agent_id for a peer agent.
	To   string `json:"to"`
	Text string `json:"text"`
}

// SendToResult acknowledges delivery of send_to.
type SendToResult struct {
	To     string `json:"to"`
	Status string `json:"status"`
}

// AgentMessageEvent is posted as an ExternalEvent when one agent messages another.
type AgentMessageEvent struct {
	Type string `json:"type"` // agent_message
	From string `json:"from"`
	Text string `json:"text"`
}

type JobStatus string

const (
	JobPending JobStatus = "pending"
	JobRunning JobStatus = "running"
	JobStopped JobStatus = "stopped"
)

type BashRequest struct {
	// Name is a short label the user can recognize (e.g. "read-config", "start-server").
	Name    string `json:"name"`
	Command string `json:"command"`
}

// JobAccepted is the ToolResult when run_bash exceeds SyncWait and stays async.
type JobAccepted struct {
	JobID   string    `json:"job_id"`
	Name    string    `json:"name"`
	Status  JobStatus `json:"status"`
	Command string    `json:"command,omitempty"`
	Async   bool      `json:"async"`
}

// BashCompleted is the ToolResult when run_bash finishes within SyncWait.
type BashCompleted struct {
	JobID     string    `json:"job_id"`
	Name      string    `json:"name"`
	Status    JobStatus `json:"status"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	Error     string    `json:"error,omitempty"`
	Stdout    string    `json:"stdout"`
	Stderr    string    `json:"stderr"`
	Truncated bool      `json:"truncated,omitempty"`
	Sync      bool      `json:"sync"`
}

// JobFinishedEvent is posted as an ExternalEvent when a bash job stops.
type JobFinishedEvent struct {
	Type        string    `json:"type"`
	JobID       string    `json:"job_id"`
	Name        string    `json:"name"`
	Status      JobStatus `json:"status"`
	ExitCode    *int      `json:"exit_code,omitempty"`
	Error       string    `json:"error,omitempty"`
	Truncated   bool      `json:"truncated,omitempty"`
	StdoutTotal int       `json:"stdout_total"`
	StderrTotal int       `json:"stderr_total"`
}

type JobSummary struct {
	JobID      string     `json:"job_id"`
	Name       string     `json:"name"`
	Status     JobStatus  `json:"status"`
	Command    string     `json:"command,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	Error      string     `json:"error,omitempty"`
	Truncated  bool       `json:"truncated,omitempty"`
	StdoutLen  int        `json:"stdout_len"`
	StderrLen  int        `json:"stderr_len"`
}

type JobReadRequest struct {
	JobID        string `json:"job_id"`
	StdoutOffset int    `json:"stdout_offset,omitempty"`
	StdoutSize   int    `json:"stdout_size,omitempty"`
	StderrOffset int    `json:"stderr_offset,omitempty"`
	StderrSize   int    `json:"stderr_size,omitempty"`
}

type JobSnapshot struct {
	JobSummary
	Stdout       string `json:"stdout"`
	StdoutOffset int    `json:"stdout_offset"`
	StdoutSize   int    `json:"stdout_size"`
	Stderr       string `json:"stderr"`
	StderrOffset int    `json:"stderr_offset"`
	StderrSize   int    `json:"stderr_size"`
}

// BashResult is the terminal capture used by the executor.
type BashResult struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	ExitCode  *int   `json:"exit_code"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Executor runs one host-approved Bash request.
type Executor interface {
	Execute(context.Context, BashRequest) BashResult
	// Start launches the command and streams output into the writers until Wait returns.
	Start(context.Context, BashRequest, io.Writer, io.Writer) (Waiter, error)
}

// Waiter is a started Bash process.
type Waiter interface {
	Wait() BashResult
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
	ListJobs() []JobSummary
	ReadJob(JobReadRequest) (JobSnapshot, error)
}

// Recovery prepares results for tool calls interrupted by a previous session.
type Recovery interface {
	Recover(zeroloop.AgentRef, zeroloop.AgentRecord, []zeroloop.QueuedEvent) []zeroloop.Event
}
