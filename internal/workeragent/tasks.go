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
	"os"
	"path/filepath"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/intent"
	"github.com/akzj/zeroloop/pkg/engine"
)

type JobKeyService interface {
	SealInput(context.Context, keyservice.Job, string, []byte) (centersecret.Envelope, error)
	OpenSnapshot(context.Context, keyservice.Job, centersecret.Envelope) ([]byte, error)
	Read(context.Context, centerpolicy.Subject, keyservice.Job) ([]byte, error)
}

// JobClient submits Worker-signed jobs to Center over Worker mTLS.
// Shell commands are sealed before submit; content_ref is an opaque sealed-object id.
type JobClient struct {
	KeyService JobKeyService
	Keys       *edgeauth.Directory
	WorkerID   string
	HTTP       *http.Client
	BaseURL    string
	SignKey    ed25519.PrivateKey
	PendingDir string
}

// ErrExecutorBusy means Store definitively declined this submission.
var ErrExecutorBusy = errors.New("executor at capacity")
var errSubmissionUnknown = errors.New("job submission outcome unknown")

func (c *JobClient) SubmitShell(ctx context.Context, ref engine.AgentRef, executorID, input, sourceID, jobID string) (string, error) {
	return c.submitShell(ctx, ref, executorID, input, sourceID, jobID, 600)
}
func (c *JobClient) submitShell(ctx context.Context, ref engine.AgentRef, executorID, input, sourceID, jobID string, timeout int) (string, error) {
	if c == nil || c.HTTP == nil || c.KeyService == nil || c.BaseURL == "" || len(c.SignKey) != ed25519.PrivateKeySize || !centeridentity.ValidNodeID(c.WorkerID) {
		return "", errors.New("job client unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !idPattern.MatchString(string(ref.WorkspaceID)) || !idPattern.MatchString(string(ref.AgentID)) ||
		!idPattern.MatchString(jobID) || !idPattern.MatchString(executorID) {
		return "", errors.New("invalid job request")
	}
	if err := centerprotocol.ValidateShell(input); err != nil {
		return "", err
	}
	job := keyservice.Job{ID: jobID, Workspace: string(ref.WorkspaceID), Agent: string(ref.AgentID), Executor: executorID}
	sealStart := time.Now()
	pending, err := c.prepareInput(ctx, job, []byte(input))
	contentRef, sealed := pending.Ref, pending.Envelope
	if err != nil {
		return "", err
	}
	payload := centertask.Payload{TimeoutSec: timeout,
		WorkerID: c.WorkerID, Purpose: contentRef, Version: centertask.VersionShellV1,
		ContentHash: centertask.HashContent(sealed.SignedBytes()),
		Permission:  contentRef, TargetID: executorID, JobID: jobID,
		ExpiresAt: time.Now().Add(2 * time.Minute).UTC().Truncate(time.Second),
	}
	if _, _, err := centerprotocol.DecodeFileJob(input); err == nil {
		payload.ParamsHash = centertask.FileParamsHash()
	}
	sig, err := centertask.Sign(c.SignKey, payload)
	if err != nil {
		return "", err
	}
	if contentRef == input {
		return "", errors.New("content_ref must not equal plaintext command")
	}
	body, err := json.Marshal(map[string]any{
		"id": jobID, "executor_id": executorID, "content_ref": contentRef,
		"authorization": centerpolicy.Request{
			WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID),
			ExecutorID: executorID, Operation: centerpolicy.OperationShell,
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
	req.Header.Set("X-Zeroloop-Dispatch", "immediate")
	if tr := traceFor(ctx); tr != nil {
		tr.Seal += time.Since(sealStart)
	}
	sent := time.Now()
	res, err := c.HTTP.Do(req)
	defer traceRPC(ctx, "submit", sent, res)
	if err != nil {
		return jobID, errors.Join(errSubmissionUnknown, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if res.StatusCode == http.StatusTooManyRequests && res.Header.Get("X-Zeroloop-Dispatch") == "busy" {
			return "", ErrExecutorBusy
		}
		code := toolHTTPError(res.StatusCode)
		if res.StatusCode >= 400 && res.StatusCode < 500 && res.StatusCode != http.StatusRequestTimeout {
			return "", code
		}
		return jobID, errors.Join(errSubmissionUnknown, code)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	var out struct {
		ID string `json:"id"`
	}
	if err != nil || len(raw) > 1<<20 || json.Unmarshal(raw, &out) != nil || out.ID != jobID {
		return jobID, errSubmissionUnknown
	}
	c.clearPendingInput(jobID)
	return out.ID, nil
}

func newJobID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type agentTools struct {
	applyIntent   func(context.Context, engine.AgentRef, engine.Delivery) (bool, error)
	replyKeys     replyKeyIssuer
	jobs          *JobClient
	post          func(context.Context, engine.AgentRef, engine.Event) (engine.EventSeq, error)
	control       *toolClient
	listExecutors func(context.Context, storeprotocol.ChatOrigin) ([]storeprotocol.AvailableExecutor, error)
}

func (t agentTools) Handle(ctx context.Context, ref engine.AgentRef, d engine.Delivery) error {
	switch d.Message.Kind {
	case engine.AssistantMessage:
		return t.deliverText(ctx, ref, d)
	case engine.ToolCall:
		// Only previously committed calls can reach here after disabling the tools.
		if intent.IsTool(d.Message.ToolName) && t.applyIntent != nil {
			start := time.Now()
			call := summarizeToolCall(d)
			ctx = context.WithValue(ctx, toolTraceKey{}, &call.Trace)
			t.recordToolCall(ctx, ref, d.SourceEventID, call)
			before := time.Now()
			ok, err := t.applyIntent(ctx, ref, d)
			call.Trace.Local = time.Since(before)
			call.Trace.Tool = time.Since(start)
			if err != nil {
				return err
			}
			call.State = centerprotocol.ToolCompleted
			if !ok {
				call.State = centerprotocol.ToolFailed
			}
			t.recordToolCall(ctx, ref, d.SourceEventID, call)
			return nil
		}
		return t.handleTool(ctx, ref, d)
	default:
		return errors.New("unsupported Agent delivery")
	}
}

func (t agentTools) result(ctx context.Context, ref engine.AgentRef, d engine.Delivery, value any) error {
	payload, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = t.post(ctx, ref, engine.Event{ID: d.ID + ":result", Kind: engine.ToolResult, CallID: d.Message.CallID, Payload: payload})
	return err
}

type pendingInput struct {
	Job      keyservice.Job
	Ref      string
	Envelope centersecret.Envelope
}

func (c *JobClient) prepareInput(ctx context.Context, job keyservice.Job, input []byte) (pendingInput, error) {
	ref, err := newJobID()
	if err != nil {
		return pendingInput{}, err
	}
	if c.Keys == nil {
		env, err := c.KeyService.SealInput(ctx, job, ref, input)
		return pendingInput{job, ref, env}, err
	}
	if c.PendingDir == "" {
		return pendingInput{}, errors.New("pending input directory required")
	}
	path := filepath.Join(c.PendingDir, job.ID+".json")
	if err := os.MkdirAll(c.PendingDir, 0700); err != nil {
		return pendingInput{}, err
	}
	target, err := c.Keys.Key(ctx, job.Executor, edgeauth.ExecutorInput)
	if err != nil {
		return pendingInput{}, err
	}
	service, err := c.Keys.Key(ctx, edgeauth.OutputSubject, edgeauth.Output)
	if err != nil {
		return pendingInput{}, err
	}
	var pending pendingInput
	err = jsonfile.Read(path, &pending)
	if errors.Is(err, os.ErrNotExist) {
		env, err := centersecret.SealEdge(centersecret.Scope{JobID: job.ID, Purpose: centersecret.Input, Ref: ref}, input, target, service)
		if err != nil {
			return pendingInput{}, err
		}
		pending = pendingInput{job, ref, env}
		if err := jsonfile.Write(path, pending); err != nil {
			return pendingInput{}, err
		}
	} else if err != nil {
		return pendingInput{}, err
	} else if pending.Job != job || pending.Envelope.Version != centersecret.EdgeVersion || !pending.Envelope.Valid() || len(pending.Envelope.Recipients) != 2 {
		return pendingInput{}, errors.New("pending input does not match job")
	} else if pending.Envelope.Recipients[0].KeyID != centersecret.KeyID(target.Bytes()) ||
		pending.Envelope.Recipients[1].KeyID != centersecret.KeyID(service.Bytes()) {
		return pendingInput{}, errors.New("pending input uses superseded recipient keys; resubmit as a new job")
	}
	return pending, nil
}

func (c *JobClient) clearPendingInput(jobID string) {
	if c.PendingDir != "" && idPattern.MatchString(jobID) {
		_ = os.Remove(filepath.Join(c.PendingDir, jobID+".json"))
	}
}
