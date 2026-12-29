package centerprotocol

import (
	"encoding/json"
	"time"
)

const (
	ExecutorPath             = "/v1/executor"
	ExecutorSubprotocol      = "zeroloop.executor"
	ExecutorDrainSubprotocol = "zeroloop.executor.drain.v1"
	ExecutorStartWindow      = 3 * time.Second
	ExecutorFrameLimit       = 2 << 20
)

type ExecutorFrame struct {
	Type       string          `json:"type"`
	JobID      string          `json:"job_id"`
	DispatchID string          `json:"dispatch_id"`
	ContentRef string          `json:"content_ref,omitempty"`
	State      JobState        `json:"state,omitempty"`
	Signed     json.RawMessage `json:"signed,omitempty"`
	Sealed     json.RawMessage `json:"sealed,omitempty"`
	StartBy    *time.Time      `json:"start_by,omitempty"`
}

type ExecutorReply struct {
	Type       string `json:"type"`
	JobID      string `json:"job_id"`
	DispatchID string `json:"dispatch_id"`
	Result     *struct {
		TimedOut  bool   `json:"timed_out,omitempty"`
		Cancelled bool   `json:"cancelled,omitempty"`
		ExitCode  *int   `json:"exit_code"`
		LogsRef   string `json:"logs_ref"`
	} `json:"result"`
}
