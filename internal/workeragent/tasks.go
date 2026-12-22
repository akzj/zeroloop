package workeragent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerkeysvc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/remoteexec"
)

type JobKeyService interface {
	SealInput(context.Context, centerkeysvc.Job, string, []byte) (centersecret.Envelope, error)
	OpenSnapshot(context.Context, centerkeysvc.Job, centersecret.Envelope) ([]byte, error)
	Read(context.Context, centerpolicy.Subject, centerkeysvc.Job) ([]byte, error)
}

// JobClient submits Worker-signed jobs to Center over Worker mTLS.
// Task names are sealed before submit; content_ref is an opaque sealed-object id.
type JobClient struct {
	KeyService JobKeyService
	WorkerID   string
	HTTP       *http.Client
	BaseURL    string
	SignKey    ed25519.PrivateKey
}

func (c *JobClient) SubmitRegistered(ctx context.Context, ref zeroloop.AgentRef, executorID, task, sourceID, jobID string) (string, error) {
	return c.submit(ctx, ref, executorID, task, centerpolicy.OperationTask, centertask.VersionTaskV1, sourceID, jobID)
}

func (c *JobClient) submit(ctx context.Context, ref zeroloop.AgentRef, executorID, input, operation, version, sourceID, jobID string) (string, error) {
	if c == nil || c.HTTP == nil || c.KeyService == nil || c.BaseURL == "" || len(c.SignKey) != ed25519.PrivateKeySize || !centeridentity.ValidNodeID(c.WorkerID) {
		return "", errors.New("job client unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !idPattern.MatchString(string(ref.WorkspaceID)) || !idPattern.MatchString(string(ref.AgentID)) ||
		!idPattern.MatchString(executorID) || (operation == centerpolicy.OperationTask && !idPattern.MatchString(input)) {
		return "", errors.New("invalid task request")
	}
	if operation == centerpolicy.OperationShell {
		if err := remoteexec.ValidateShell(input); err != nil {
			return "", err
		}
	}
	contentRef, err := newJobID()
	if err != nil {
		return "", err
	}
	sealed, err := c.KeyService.SealInput(ctx, centerkeysvc.Job{
		ID: jobID, Workspace: string(ref.WorkspaceID), Agent: string(ref.AgentID), Executor: executorID,
	}, contentRef, []byte(input))
	if err != nil {
		return "", err
	}
	payload := centertask.Payload{
		WorkerID: c.WorkerID, Purpose: contentRef, Version: version,
		ContentHash: centertask.HashContent(sealed.Ciphertext),
		Permission:  contentRef, TargetID: executorID, JobID: jobID,
		ExpiresAt: time.Now().Add(2 * time.Minute).UTC().Truncate(time.Second),
	}
	sig, err := centertask.Sign(c.SignKey, payload)
	if err != nil {
		return "", err
	}
	if contentRef == input {
		return "", errors.New("content_ref must not equal plaintext task")
	}
	body, err := json.Marshal(map[string]any{
		"id": jobID, "executor_id": executorID, "content_ref": contentRef,
		"authorization": centerpolicy.Request{
			WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID),
			ExecutorID: executorID, Operation: operation,
		},
		"envelope": centertask.NewEnvelope(payload, sig),
		"sealed":   sealed,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/jobs", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Zeroloop-Source-Event", sourceID)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return "", toolHTTPError(res.StatusCode)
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
	jobs    *JobClient
	post    func(context.Context, zeroloop.AgentRef, zeroloop.Event) (zeroloop.EventSeq, error)
	control *toolClient
}

func (t taskTools) Handle(ctx context.Context, ref zeroloop.AgentRef, d zeroloop.Delivery) error {
	switch d.Message.Kind {
	case zeroloop.AssistantMessage:
		return nil // user-visible messages are explicit send_to effects
	case zeroloop.ToolCall:
		return t.handleTool(ctx, ref, d)
	default:
		return errors.New("unsupported Agent delivery")
	}
}

func (t taskTools) result(ctx context.Context, ref zeroloop.AgentRef, d zeroloop.Delivery, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = t.post(ctx, ref, zeroloop.Event{ID: d.ID + ":result", Kind: zeroloop.ToolResult, CallID: d.Message.CallID, Payload: payload})
	return err
}
