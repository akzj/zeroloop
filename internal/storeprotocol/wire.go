package storeprotocol

import (
	"crypto/ed25519"
	"encoding/json"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
)

const PathPrefix = "/v1/"

type LookupRequest struct{ Key string }
type RegistrationRequest struct{ Actor, ID, Name string }
type AuditPageRequest struct {
	Cursor uint64
	Limit  int
}
type AttachRequest struct{ Executor, Center string }
type DispatchRequest struct {
	Slots             int
	Session           Session
	JobID, DispatchID string
	Result            Result
}

type PreparedDispatch struct {
	Job    Job
	Signed json.RawMessage
	Sealed json.RawMessage
}

type AgentOwnerLookupRequest struct {
	Ref      ChatRef
	WorkerID string
}

type ToolCallRecordRequest struct {
	Origin ChatOrigin
	Call   ToolCallUpdate
}

type CancelAgentJobRequest struct {
	Scope JobScope
	ID    string
}

type InviteCreateRequest struct {
	Actor string
	Spec  InvitationSpec
}
type InviteRedeemRequest struct {
	ID        string
	TokenHash [32]byte
	KeyHash   [32]byte
}
type CertPublishRequest struct {
	ID          string
	TokenHash   [32]byte
	KeyHash     [32]byte
	Certificate []byte
}
type PolicyAction string

const (
	PolicyCreate PolicyAction = "create"
	PolicyUpdate PolicyAction = "update"
	PolicyDelete PolicyAction = "delete"
)

type PolicyGrantChange struct {
	Expected uint64       `json:"expected,omitempty"`
	Action   PolicyAction `json:"action"`
	Grant    Grant        `json:"grant"`
}

type PolicyDelegationChange struct {
	Expected   uint64             `json:"expected,omitempty"`
	Action     PolicyAction       `json:"action"`
	Delegation ExecutorDelegation `json:"delegation"`
}

type ChatOwnerRequest struct {
	Owner centerpolicy.Subject
}
type ChatWorkspaceCreateRequest struct {
	Owner centerpolicy.Subject
	ID    string
}
type SpawnRequest struct {
	Origin           ChatOrigin
	DeliveryID, Task string
}
type ChatAgentCreateRequest struct {
	Spawn                      *SpawnRequest
	ChildProfile               string
	ShareExecutors             bool
	Branch                     *BranchPoint `json:"branch,omitempty"`
	ProfileID                  string
	Owner                      centerpolicy.Subject
	WorkspaceID, AgentID, Name string
}
type ChatAgentListRequest struct {
	Owner       centerpolicy.Subject
	WorkspaceID string
}
type ChatAppendRequest struct {
	Owner   centerpolicy.Subject
	Message ChatMessage
}
type ChatMessageListRequest struct {
	Anchor               string `json:",omitempty"`
	Before               *int   `json:",omitempty"`
	Owner                centerpolicy.Subject
	WorkspaceID, AgentID string
	Limit                int
	After                *int `json:",omitempty"`
}

type WorkerRegisterRequest struct {
	ID      string
	KeyHash [32]byte
}
type WorkerInviteCreateRequest struct {
	Actor string
	Spec  WorkerInvitationSpec
}
type WorkerInviteRedeemRequest struct {
	ID        string
	TokenHash [32]byte
	KeyHash   [32]byte
	SignPub   ed25519.PublicKey
}
type WorkerCertPublishRequest struct {
	ID          string
	TokenHash   [32]byte
	KeyHash     [32]byte
	Certificate []byte
}
type WorkerSignBindRequest struct {
	ID      string
	SignPub ed25519.PublicKey
}

type SealedPutRequest struct {
	ID       string
	Envelope centersecret.Envelope
}

type JobsForUserRequest struct {
	Unresolved  bool
	After       string
	User        centerpolicy.Subject
	WorkspaceID string
	AgentID     string
	ExecutorID  string
}
