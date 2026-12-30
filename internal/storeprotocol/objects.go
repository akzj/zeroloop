package storeprotocol

import (
	"context"
	"encoding/json"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
)

type JobReadRequest struct {
	Scope JobScope
	ID    string
}

type CancelSummary struct {
	Cancelled  int `json:"cancelled"`
	Cancelling int `json:"cancelling"`
	Unknown    int `json:"unknown"`
}

type JobTools interface {
	CancelActiveJobs(context.Context, JobScope) (CancelSummary, error)
	JobsForAgent(context.Context, AgentJobsRequest) (JobPage, error)
	ExecutorsForAgent(context.Context, JobScope) ([]AvailableExecutor, error)
	CancelAgentJob(context.Context, JobScope, string) (Job, error)
	PublishJobOutput(context.Context, JobOutputUpdate) (struct{}, error)
	ReadAgentJob(context.Context, JobReadRequest) (JobRead, error)
}

type SealedJobSubmission struct {
	Immediate bool
	Spec      JobSpec
	Envelope  []byte
	Content   centersecret.Envelope
}

type SealedJobSubmitter interface {
	SubmitSealedJob(context.Context, SealedJobSubmission) (Job, error)
}

type Grant struct {
	ID             uint64               `json:"id,omitempty"`
	Revision       uint64               `json:"revision,omitempty"`
	Request        centerpolicy.Request `json:"request"`
	UserAllows     bool                 `json:"user_allows"`
	AgentAllows    bool                 `json:"agent_allows"`
	ExecutorAllows bool                 `json:"executor_allows"`
}

// ExecutorDelegation grants an identity the ability to opt in its Agents.
// Nonempty WorkspaceID denotes an archived, non-executable legacy rule.
type ExecutorDelegation struct {
	ExpiresAt   time.Time            `json:"expires_at,omitzero"`
	ID          uint64               `json:"id,omitempty"`
	Revision    uint64               `json:"revision,omitempty"`
	User        centerpolicy.Subject `json:"user"`
	WorkspaceID string               `json:"workspace_id"`
	ExecutorID  string               `json:"executor_id"`
	Operation   string               `json:"operation"`
}

type AgentExecutorAccessRequest struct {
	Owner centerpolicy.Subject
	ChatRef
}

type ExecutorProfile struct {
	Environment string `json:"environment"`
	Purpose     string `json:"purpose"`
	Revision    uint64 `json:"revision"`
}

type ExecutorProfileUpdate struct {
	ExecutorID string `json:"executor_id"`
	ExecutorProfile
}

type AgentExecutorAccessUpdate struct {
	DurationMinutes int
	RevokeAll       bool
	AgentExecutorAccessRequest
	Expected   uint64
	ExecutorID string
	Operation  string
	Enabled    bool
}

type AgentExecutorPermission struct {
	UserExpiresAt  time.Time `json:"user_expires_at,omitzero"`
	Environment    string    `json:"environment,omitempty"`
	Purpose        string    `json:"purpose,omitempty"`
	Online         bool      `json:"online"`
	ExpiresAt      time.Time `json:"expires_at,omitzero"`
	PolicyRevision uint64    `json:"policy_revision"`
	ExecutorID     string    `json:"executor_id"`
	ExecutorName   string    `json:"executor_name"`
	Operation      string    `json:"operation"`
	Enabled        bool      `json:"enabled"`
}

type ExecutionPolicyRequest struct {
	After       uint64
	WorkspaceID string
	AgentID     string
	ExecutorID  string
	User        *centerpolicy.Subject
}

type UserEmail struct {
	User  centerpolicy.Subject `json:"user"`
	Email string               `json:"email"`
}

type ExecutionPolicy struct {
	UserEmails  []UserEmail                `json:"user_emails,omitempty"`
	Profiles    map[string]ExecutorProfile `json:"profiles,omitempty"`
	Next        uint64                     `json:"next,omitempty"`
	Revision    uint64                     `json:"revision"`
	Grants      []Grant                    `json:"grants"`
	Delegations []ExecutorDelegation       `json:"delegations"`
}

type AgentJobsRequest struct {
	Scope JobScope
	After string
}

type JobPage = centerprotocol.JobPage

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

// ExecutorDirectoryPage is an administrator inventory, not a permission list.
type ExecutorDirectoryPage struct {
	Items []ExecutorDirectoryEntry `json:"items"`
	Next  string                   `json:"next,omitempty"`
}
type ExecutorDirectoryEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

// AccessDirectoryPage lists workspace owners for user authorization.
type AccessDirectoryPage struct {
	Items []AccessWorkspace `json:"items"`
	Next  string            `json:"next,omitempty"`
}
type AccessWorkspace struct {
	OwnerEmail string               `json:"owner_email,omitempty"`
	ID         string               `json:"id"`
	Owner      centerpolicy.Subject `json:"owner"`
}
