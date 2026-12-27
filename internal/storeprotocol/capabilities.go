package storeprotocol

import (
	"context"
	"crypto/ed25519"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

// Readiness checks whether the current authoritative state can be served.
type Readiness interface {
	Ready(context.Context) error
}

type WorkerDirectory interface {
	WorkerExecutors(context.Context, string, ChatOrigin) ([]AvailableExecutor, error)
}

type PolicyManagement interface {
	AccessDirectory(context.Context, LookupRequest) (AccessDirectoryPage, error)
	ExecutorDirectory(context.Context, LookupRequest) (ExecutorDirectoryPage, error)
	ChangeExecutorProfile(context.Context, ExecutorProfileUpdate) (uint64, error)
	ChangePolicyGrant(context.Context, PolicyGrantChange) (uint64, error)
	ChangePolicyDelegation(context.Context, PolicyDelegationChange) (uint64, error)
	ExecutionPolicy(context.Context, ExecutionPolicyRequest) (ExecutionPolicy, error)
}

type AgentAccess interface {
	AgentExecutorAccess(context.Context, AgentExecutorAccessRequest) ([]AgentExecutorPermission, error)
	SetAgentExecutorAccess(context.Context, AgentExecutorAccessUpdate) (AgentExecutorPermission, error)
}

type WorkerEnrollment interface {
	CreateWorkerInvite(context.Context, string, WorkerInvitationSpec) error
	RedeemWorkerInvite(context.Context, string, [32]byte, [32]byte, ed25519.PublicKey) (Worker, error)
	PublishWorkerCertificate(context.Context, string, [32]byte, [32]byte, []byte) ([]byte, error)
	BindWorkerSignKey(context.Context, string, ed25519.PublicKey) error
	WorkerSignKey(context.Context, string) (ed25519.PublicKey, error)
}

type UserJobs interface {
	ListJobsForUser(context.Context, JobsForUserRequest) (JobPage, error)
}

type Workspaces interface {
	WorkspaceAccess(context.Context, string) (centerprotocol.WorkspaceAccess, error)
	HandoffWorkspace(context.Context, centerprotocol.WorkspaceHandoff) (struct{}, error)
}
