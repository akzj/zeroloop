package centerprotocol

import (
	"encoding/json"
	"time"
)

const (
	ExecutorPath                = "/v1/executor"
	ExecutorSubprotocol         = "zeroloop.executor.v1"
	ExecutorRecoverySubprotocol = "zeroloop.executor.v2"
	ExecutorPushSubprotocol     = "zeroloop.executor.v3"
	ExecutorStartWindow         = 3 * time.Second
	ExecutorPushFrameLimit      = 2 << 20
)

type ExecutorFrame struct {
	Type       string          `json:"type"`
	JobID      string          `json:"job_id"`
	DispatchID string          `json:"dispatch_id"`
	ContentRef string          `json:"content_ref,omitempty"`
	State      JobState        `json:"state,omitempty"`
	Revision   uint64          `json:"revision,omitempty"`
	Signed     json.RawMessage `json:"signed,omitempty"`
	Sealed     json.RawMessage `json:"sealed,omitempty"`
	StartBy    *time.Time      `json:"start_by,omitempty"`
}

type ExecutorReply struct {
	Type       string `json:"type"`
	JobID      string `json:"job_id"`
	DispatchID string `json:"dispatch_id"`
	Result     *struct {
		ExitCode *int   `json:"exit_code"`
		LogsRef  string `json:"logs_ref"`
	} `json:"result"`
}
