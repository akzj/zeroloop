package workeragent

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centertask"
)

type toolClient struct {
	http *http.Client
	base string
}

type toolRequest struct {
	ExecutorID string `json:"executor_id"`
	JobID      string `json:"job_id"`
	Recipient  string `json:"id"`
	Message    string `json:"message"`
	DeliveryID string `json:"delivery_id"`
}
type jobStatus struct {
	ID              string               `json:"job_id"`
	ExecutorID      string               `json:"executor_id"`
	State           centerstore.JobState `json:"state"`
	CancelRequested bool                 `json:"cancel_requested"`
	ExitCode        *int                 `json:"exit_code,omitempty"`
}

func status(job centerstore.Job) jobStatus {
	result := jobStatus{ID: job.Spec.ID, ExecutorID: job.Spec.ExecutorID, State: job.State, CancelRequested: job.CancelRequested}
	if job.State == centerstore.Finished {
		result.ExitCode = &job.Result.ExitCode
	}
	return result
}

type toolHTTPError int

func (e toolHTTPError) Error() string {
	return fmt.Sprintf("Center tool request returned HTTP %d", int(e))
}

func (c *toolClient) call(ctx context.Context, turn, action string, q toolRequest, result any) error {
	if c == nil || turn == "" {
		return errors.New("no active Center turn")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	body, err := json.Marshal(q)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/agent-tools/"+action, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Zeroloop-Turn", turn)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return toolHTTPError(resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(result)
}

func (t taskTools) handleTool(ctx context.Context, ref zeroloop.AgentRef, delivery zeroloop.Delivery) error {
	if t.control == nil || t.turnID == nil {
		return errors.New("Center tools unavailable")
	}
	call := delivery.Message.ToolName
	turn := t.turnID()
	value, err := t.runTool(ctx, ref, delivery, turn)
	if err != nil {
		var code toolHTTPError
		message := "tool request failed"
		if errors.As(err, &code) {
			message = code.Error()
		}
		if errors.Is(err, errToolInput) {
			message = err.Error()
		}
		value = map[string]string{"error": message}
	}
	if receipt, ok := value.(map[string]string); call == "send_to" && err == nil && ok && receipt["id"] == "user" {
		t.markDelivered()
	}
	return t.result(ctx, ref, delivery, value)
}

var errToolInput = errors.New("invalid tool arguments")

func (t taskTools) runTool(ctx context.Context, ref zeroloop.AgentRef, d zeroloop.Delivery, turn string) (any, error) {
	if t.control == nil {
		return nil, errors.New("Center tools unavailable")
	}
	var args struct {
		ExecutorID string `json:"executor_id"`
		JobID      string `json:"job_id"`
		Recipient  string `json:"id"`
		Message    string `json:"message"`
		Shell      string `json:"shell"`
		Offset     int    `json:"offset"`
		Size       int    `json:"size"`
		Timeout    *int   `json:"timeout_sec"`
	}
	dec := json.NewDecoder(bytes.NewReader(d.Message.Payload))
	dec.DisallowUnknownFields()
	if dec.Decode(&args) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errToolInput
	}
	action := d.Message.ToolName
	q := toolRequest{ExecutorID: args.ExecutorID, JobID: args.JobID, Recipient: args.Recipient, Message: args.Message, DeliveryID: d.ID}
	if action == "send_to" {
		var result map[string]string
		err := t.control.call(ctx, turn, action, q, &result)
		return result, err
	}
	if t.jobs == nil {
		return nil, errors.New("Executor tools unavailable")
	}
	if action != "list_executors" && !idPattern.MatchString(q.ExecutorID) {
		return nil, errToolInput
	}
	switch action {
	case "list_executors":
		var executors []centerstore.AvailableExecutor
		err := t.control.call(ctx, turn, action, q, &executors)
		return map[string]any{"executors": executors}, err
	case "jobs":
		var jobs []centerstore.Job
		err := t.control.call(ctx, turn, action, q, &jobs)
		result := make([]jobStatus, 0, min(len(jobs), 100))
		for _, job := range jobs[:min(len(jobs), 100)] {
			result = append(result, status(job))
		}
		return map[string]any{"jobs": result, "truncated": len(jobs) > 100}, err
	case "cancel_job":
		var job centerstore.Job
		err := t.control.call(ctx, turn, action, q, &job)
		return status(job), err
	case "exec_command":
		if strings.TrimSpace(args.Shell) == "" || len(args.Shell) > 4096 {
			return nil, errToolInput
		}
		owner := t.owner()
		identity, _ := json.Marshal([]string{owner.Issuer, owner.ID, string(ref.WorkspaceID), string(ref.AgentID), d.ID})
		key := centertask.HashContent(identity)
		q.JobID = hex.EncodeToString(key[:16])
		var existing centerstore.JobRead
		err := t.control.call(ctx, turn, "read_job", q, &existing)
		if err != nil && !errors.Is(err, toolHTTPError(http.StatusNotFound)) {
			return nil, err
		}
		if err != nil {
			_, err = t.jobs.submit(ctx, owner, string(ref.WorkspaceID), string(ref.AgentID), q.ExecutorID, args.Shell, "shell", "shell-v1", turn, q.JobID)
			if err != nil {
				if check := t.control.call(ctx, turn, "read_job", q, &existing); check != nil {
					return nil, err
				}
			}
		}
		result, err := t.readJob(ctx, turn, q, 0, 2048, 5*time.Second, true)
		if err != nil {
			return map[string]string{"job_id": q.JobID, "executor_id": q.ExecutorID, "status": "submitted", "message": "Use read_job to check the current state."}, nil
		}
		return result, nil
	case "read_job":
		timeout := 5
		if args.Timeout != nil {
			timeout = *args.Timeout
		}
		if !idPattern.MatchString(q.JobID) || args.Offset < 0 || args.Offset > 1<<20 || args.Size < 1 || args.Size > 8192 || timeout < 0 || timeout > 5 {
			return nil, errToolInput
		}
		return t.readJob(ctx, turn, q, args.Offset, args.Size, time.Duration(timeout)*time.Second, false)
	}
	return nil, errToolInput
}

func (t taskTools) readJob(ctx context.Context, turn string, q toolRequest, offset, size int, timeout time.Duration, waitForFinish bool) (any, error) {
	deadline := time.Now().Add(timeout)
	for {
		var read centerstore.JobRead
		if err := t.control.call(ctx, turn, "read_job", q, &read); err != nil {
			return nil, err
		}
		var plain []byte
		if read.Output != nil {
			var err error
			plain, err = centersecret.Open(t.jobs.SealMaster, t.jobs.SealRecipient, *read.Output)
			if err != nil {
				return nil, err
			}
			if read.Job.OutputBytes > 0 && len(plain) != read.Job.OutputBytes {
				return nil, errors.New("invalid output length")
			}
		}
		finished := read.Job.State == centerstore.Finished || read.Job.State == centerstore.Cancelled
		if (!waitForFinish && len(plain) > offset) || finished || read.Job.State == centerstore.ResultUnknown || !time.Now().Before(deadline) {
			end := offset
			chunk := ""
			if offset < len(plain) {
				end = min(offset+size, len(plain))
				chunk = strings.ToValidUTF8(string(plain[offset:end]), "�")
			}
			return struct {
				jobStatus
				Output     string `json:"output"`
				NextOffset int    `json:"next_offset"`
				EOF        bool   `json:"eof"`
			}{status(read.Job), chunk, end, finished && end >= len(plain)}, nil
		}
		timer := time.NewTimer(min(250*time.Millisecond, time.Until(deadline)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

type toolDefinition struct {
	name, description string
	schema            map[string]any
}

func agentToolDefinitions(c Config) []toolDefinition {
	schema := func(fields map[string]any) map[string]any {
		required := make([]string, 0, len(fields))
		for name := range fields {
			required = append(required, name)
		}
		slices.Sort(required)
		return map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false}
	}
	text := map[string]string{"type": "string"}
	number := map[string]string{"type": "integer"}
	tools := []toolDefinition{}
	if c.ToolHTTP != nil {
		tools = append(tools, toolDefinition{"send_to", "Deliver a message to id=user or another Agent ID in this workspace.", schema(map[string]any{"id": text, "message": text})})
	}
	if c.ToolHTTP != nil && c.Jobs != nil {
		tools = append(tools,
			toolDefinition{"exec_command", "Run shell in an authorized isolated Executor. Returns output if available and a job_id within the initial five-second wait.", schema(map[string]any{"executor_id": text, "shell": text})},
			toolDefinition{"list_executors", "List Executors and operations granted to this Agent.", schema(map[string]any{})},
			toolDefinition{"jobs", "List this Agent's jobs on the given Executor.", schema(map[string]any{"executor_id": text})},
			toolDefinition{"cancel_job", "Request cancellation of this Agent's job on the specified Executor.", schema(map[string]any{"executor_id": text, "job_id": text})},
			toolDefinition{"read_job", "Read a byte range of output and current job status. timeout_sec=null defaults to 5; range 0–5 seconds, size 1–8192.", schema(map[string]any{"executor_id": text, "job_id": text, "offset": number, "size": number, "timeout_sec": map[string]any{"type": []string{"integer", "null"}}})},
		)
	}
	return tools
}
