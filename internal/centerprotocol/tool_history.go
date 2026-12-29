package centerprotocol

import (
	"time"
)

type ToolCallState string

const (
	ToolRunning   ToolCallState = "running"
	ToolCompleted ToolCallState = "completed"
	ToolFailed    ToolCallState = "failed"
)

type ToolCall struct {
	ID                 string        `json:"id"`
	Name               string        `json:"name"`
	Intent             string        `json:"intent,omitempty"`
	State              ToolCallState `json:"state"`
	At                 time.Time     `json:"at"`
	FinishedAt         time.Time     `json:"finished_at,omitzero"`
	ExecutorID         string        `json:"executor_id,omitempty"`
	JobID              string        `json:"job_id,omitempty"`
	Recipient          string        `json:"recipient,omitempty"`
	JobState           JobState      `json:"job_state,omitempty"`
	JobCancelRequested bool          `json:"job_cancel_requested,omitempty"`
	JobTimedOut        bool          `json:"job_timed_out,omitempty"`
	JobCancelled       bool          `json:"job_cancelled,omitempty"`
	JobOutputBytes     int           `json:"job_output_bytes,omitempty"`
	JobExitCode        *int          `json:"job_exit_code,omitempty"`
}

type ToolCallUpdate struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Intent     string        `json:"intent,omitempty"`
	State      ToolCallState `json:"state"`
	ExecutorID string        `json:"executor_id,omitempty"`
	JobID      string        `json:"job_id,omitempty"`
	Recipient  string        `json:"recipient,omitempty"`
}
