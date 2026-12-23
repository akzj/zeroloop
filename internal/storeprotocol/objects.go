package storeprotocol

import (
	"context"
	"encoding/json"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
)

type JobReadRequest struct {
	Scope JobScope
	ID    string
}

type JobTools interface {
	JobsForAgent(context.Context, JobScope) ([]Job, error)
	ExecutorsForAgent(context.Context, JobScope) ([]AvailableExecutor, error)
	CancelAgentJob(context.Context, JobScope, string) (Job, error)
	PublishJobOutput(context.Context, JobOutputUpdate) (struct{}, error)
	ReadAgentJob(context.Context, JobReadRequest) (JobRead, error)
}

// Envelopes persists Worker-signed opaque job envelopes until Executor launch.
type Envelopes interface {
	PutEnvelope(ctx context.Context, jobID string, raw []byte) error
	GetEnvelope(ctx context.Context, jobID string) ([]byte, error)
}

type SealedJobSubmission struct {
	Spec     JobSpec
	Envelope []byte
	Content  centersecret.Envelope
}

type SealedJobSubmitter interface {
	SubmitSealedJob(context.Context, SealedJobSubmission) (Job, error)
}

type Grant struct {
	Request        centerpolicy.Request `json:"request"`
	UserAllows     bool                 `json:"user_allows"`
	AgentAllows    bool                 `json:"agent_allows"`
	ExecutorAllows bool                 `json:"executor_allows"`
}

// SealedObjects persists centersecret envelopes. Center stores ciphertext only
// and never holds the seal master.
type SealedObjects interface {
	PutSealed(ctx context.Context, id string, env centersecret.Envelope) error
	GetSealed(ctx context.Context, id string) (centersecret.Envelope, error)
}

func EncodeSealed(env centersecret.Envelope) ([]byte, error) {
	if !env.Valid() {
		return nil, ErrInvalid
	}
	return json.Marshal(env.Clone())
}

func DecodeSealed(raw []byte) (centersecret.Envelope, error) {
	var env centersecret.Envelope
	if json.Unmarshal(raw, &env) != nil || !env.Valid() {
		return centersecret.Envelope{}, ErrInvalid
	}
	return env.Clone(), nil
}
