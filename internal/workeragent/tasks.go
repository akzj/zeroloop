package workeragent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centertask"
)

const taskTool = "run_registered_task"

// JobClient submits Worker-signed jobs to Center over Worker mTLS.
type JobClient struct {
	HTTP    *http.Client
	BaseURL string
	SignKey ed25519.PrivateKey
}

func (c *JobClient) Submit(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID, executorID, task string) (string, error) {
	if c == nil || c.HTTP == nil || c.BaseURL == "" || len(c.SignKey) == 0 {
		return "", errors.New("job client unavailable")
	}
	if !idPattern.MatchString(workspaceID) || !idPattern.MatchString(agentID) ||
		!idPattern.MatchString(executorID) || !idPattern.MatchString(task) {
		return "", errors.New("invalid task request")
	}
	jobID, err := newJobID()
	if err != nil {
		return "", err
	}
	payload := centertask.Payload{
		Purpose: task, Version: "v1",
		ContentHash: centertask.HashContent([]byte(task)),
		Permission:  task, TargetID: executorID, JobID: jobID,
		ExpiresAt: time.Now().Add(2 * time.Minute).UTC().Truncate(time.Second),
	}
	sig, err := centertask.Sign(c.SignKey, payload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"id": jobID, "executor_id": executorID, "content_ref": task,
		"authorization": centerpolicy.Request{
			User: owner, WorkspaceID: workspaceID, AgentID: agentID,
			ExecutorID: executorID, Operation: "task",
		},
		"envelope": centertask.NewEnvelope(payload, sig),
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/jobs", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("job submit %d: %s", res.StatusCode, raw)
	}
	var out struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &out) != nil || out.ID == "" {
		return "", errors.New("invalid job submit response")
	}
	return out.ID, nil
}

func newJobID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type taskTools struct {
	jobs  *JobClient
	post  func(context.Context, zeroloop.AgentRef, zeroloop.Event) (zeroloop.EventSeq, error)
	owner func() centerpolicy.Subject
}

func (t taskTools) Handle(ctx context.Context, ref zeroloop.AgentRef, out zeroloop.Delivery) error {
	switch out.Message.Kind {
	case zeroloop.AssistantMessage:
		return nil
	case zeroloop.Wait:
		if out.Message.ToolName != waitTool {
			return errors.New("unsupported wait tool")
		}
		return nil
	case zeroloop.ToolCall:
		if out.Message.ToolName != taskTool || out.Message.CallID == "" {
			return errors.New("unsupported tool")
		}
		var args struct {
			ExecutorID string `json:"executor_id"`
			Task       string `json:"task"`
		}
		if json.Unmarshal(out.Message.Payload, &args) != nil || args.ExecutorID == "" || args.Task == "" {
			return errors.New("invalid task tool arguments")
		}
		if t.jobs == nil || t.post == nil || t.owner == nil {
			return errors.New("task submit unavailable")
		}
		jobID, err := t.jobs.Submit(ctx, t.owner(), string(ref.WorkspaceID), string(ref.AgentID), args.ExecutorID, args.Task)
		if err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]string{"job_id": jobID})
		_, err = t.post(ctx, ref, zeroloop.Event{
			ID: out.ID + ":result", Kind: zeroloop.ToolResult, CallID: out.Message.CallID, Payload: payload,
		})
		return err
	default:
		return errors.New("only assistant text and registered task tools may be delivered")
	}
}
