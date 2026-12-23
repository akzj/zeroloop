package centerprotocol

const (
	ExecutorPath                = "/v1/executor"
	ExecutorSubprotocol         = "zeroloop.executor.v1"
	ExecutorRecoverySubprotocol = "zeroloop.executor.v2"
)

type ExecutorFrame struct {
	Type       string   `json:"type"`
	JobID      string   `json:"job_id"`
	DispatchID string   `json:"dispatch_id"`
	ContentRef string   `json:"content_ref,omitempty"`
	State      JobState `json:"state,omitempty"`
	Revision   uint64   `json:"revision,omitempty"`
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
