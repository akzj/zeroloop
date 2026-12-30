package centerprotocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/akzj/zeroloop/pkg/transport"
)

const (
	ExecutorParallelSubprotocol = "zeroloop.executor.parallel.v3"
	ExecutorParallelV2          = "zeroloop.executor.parallel.v2"
	ExecutorFileSlots           = 8
	ExecutorCombinedSlots       = ExecutorSlots + ExecutorFileSlots
	ExecutorParallelV1          = "zeroloop.executor.parallel.v1"
	ExecutorSlots               = 8
	ExecutorPath                = "/v1/executor"
	ExecutorSubprotocol         = "zeroloop.executor"
	ExecutorDrainSubprotocol    = "zeroloop.executor.drain.v1"
	ExecutorStartWindow         = 3 * time.Second
	ExecutorFrameLimit          = 2 << 20
	ExecutorReplyLimit          = 2048
)

// ExecutorCapacity must match the negotiated peer, including during rolling upgrades.
func ExecutorCapacity(protocol string) int {
	switch protocol {
	case ExecutorParallelSubprotocol:
		return ExecutorCombinedSlots
	case ExecutorParallelV2:
		return ExecutorSlots
	case ExecutorParallelV1:
		return 4
	default:
		return 1
	}
}

type ExecutorFrame struct {
	// Only peers advertising a dispatch timestamp accept trace metadata in replies.
	SentUS     int64           `json:"sent_us,omitempty"`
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
	Type       string          `json:"type"`
	JobID      string          `json:"job_id,omitempty"`
	DispatchID string          `json:"dispatch_id,omitempty"`
	Result     *ExecutorResult `json:"result,omitempty"`
}

type ExecutorResult struct {
	Trace     ExecutorTrace `json:"trace,omitzero"`
	SentUS    int64         `json:"sent_us,omitempty"`
	TimedOut  bool          `json:"timed_out,omitempty"`
	Cancelled bool          `json:"cancelled,omitempty"`
	ExitCode  *int          `json:"exit_code"`
	LogsRef   string        `json:"logs_ref,omitempty"`
}

func DecodeExecutorReply(data []byte) (ExecutorReply, error) {
	var f ExecutorReply
	bad := errors.New("unsupported executor reply")
	if len(data) > ExecutorReplyLimit {
		return f, bad
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil || d.Decode(new(any)) != io.EOF {
		return f, bad
	}
	if (f.Type == "ready" || f.Type == "drain") && f.JobID == "" && f.DispatchID == "" && f.Result == nil {
		return f, nil
	}
	if f.JobID == "" || f.DispatchID == "" {
		return f, bad
	}
	if (f.Type == "received" || f.Type == "heartbeat") && f.Result == nil {
		return f, nil
	}
	if f.Type == "result" && f.Result != nil && f.Result.ExitCode != nil {
		return f, nil
	}
	return f, bad
}

// Frame limits apply even when the channel has no built-in message limit.
func writeExecutor(ctx context.Context, ch transport.Channel, message any, limit int) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("executor frame too large")
	}
	return ch.Send(ctx, data)
}

func SendExecutorFrame(ctx context.Context, ch transport.Channel, f ExecutorFrame) error {
	return writeExecutor(ctx, ch, f, ExecutorFrameLimit)
}

func SendExecutorReply(ctx context.Context, ch transport.Channel, r ExecutorReply) error {
	return writeExecutor(ctx, ch, r, ExecutorReplyLimit)
}

func ReceiveExecutorFrame(ctx context.Context, ch transport.Channel) (ExecutorFrame, error) {
	var f ExecutorFrame
	raw, err := ch.Receive(ctx)
	if err != nil {
		return f, err
	}
	if len(raw) > ExecutorFrameLimit || json.Unmarshal(raw, &f) != nil {
		return f, errors.New("invalid executor frame")
	}
	return f, nil
}
