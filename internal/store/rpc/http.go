// Package rpc adapts Store business contracts to private HTTP routes.
package rpc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Backend is the complete set of capabilities required to mount Store RPC.
// Only service composition needs the union. Consumers use narrower contracts.
type Backend interface {
	Usage(context.Context, storeprotocol.UsageQuery) (storeprotocol.UsageReport, error)
	Budget(context.Context, storeprotocol.BudgetQuery) (storeprotocol.BudgetView, error)
	storeprotocol.Readiness
	nodeStore
	policyStore
	chatStore
	jobStore
}

type nodeStore interface {
	storeprotocol.Registry
	storeprotocol.NodeAuthority
	storeprotocol.Enrollment
	storeprotocol.Workers
	storeprotocol.WorkerEnrollment
	storeprotocol.WorkerDirectory
	centeridentity.BatchRegistry
}

type policyStore interface {
	centerpolicy.Authority
	storeprotocol.PolicyManagement
	storeprotocol.AgentAccess
}

type chatStore interface {
	ArchivedAgents(context.Context, storeprotocol.ArchiveQuery) (storeprotocol.ArchivePage, error)
	ChangeLifecycle(context.Context, storeprotocol.LifecycleRequest) (storeprotocol.Agent, error)
	Profiles(context.Context, storeprotocol.ProfileQuery) (storeprotocol.ProfileResult, error)
	CreateAgentWithProfile(context.Context, storeprotocol.ChatAgentCreateRequest) (storeprotocol.Agent, error)
	ImageAccess(context.Context, centerprotocol.ImageScope) (centerprotocol.ImageAccess, error)
	centerprotocol.AgentEventSource
	storeprotocol.Chat
	storeprotocol.ToolHistory
	storeprotocol.InboxQueue
	storeprotocol.Workspaces
}

type jobStore interface {
	storeprotocol.Dispatch
	storeprotocol.ReadyExecutors
	storeprotocol.SealedJobSubmitter
	storeprotocol.SealedObjects
	storeprotocol.UserJobs
	storeprotocol.JobTools
}

// Handler contains privileged operations. Use the role-specific wrappers
// before exposing any route to runtime or remote callers.
func Handler(s Backend) http.Handler {
	m := dispatchRoutes(s)
	bind(m, "ready", func(ctx context.Context, _ struct{}) (struct{}, error) { return struct{}{}, s.Ready(ctx) })
	bind(m, "usage", s.Usage)
	bind(m, "budget", s.Budget)
	bindNodes(m, s)
	bindPolicy(m, s)
	bindChat(m, s)
	bindJobs(m, s)
	return m
}

func bindNodes(m *http.ServeMux, s nodeStore) {
	bind(m, "register", func(ctx context.Context, q storeprotocol.RegistrationRequest) (storeprotocol.Executor, error) {
		return s.RegisterExecutor(ctx, q.Actor, q.ID, q.Name)
	})
	bind(m, "revoke", func(ctx context.Context, q storeprotocol.RegistrationRequest) (storeprotocol.Executor, error) {
		return s.RevokeExecutor(ctx, q.Actor, q.ID)
	})
	bind(m, "deregister", func(ctx context.Context, q storeprotocol.RegistrationRequest) (storeprotocol.Executor, error) {
		return s.DeregisterExecutor(ctx, q.Actor, q.ID)
	})
	bind(m, "lookup", func(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.Executor, error) {
		return s.LookupExecutor(ctx, q.Key)
	})
	bind(m, "resolve", func(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.Executor, error) {
		return s.ResolveExecutor(ctx, q.Key)
	})
	bind(m, "audit", func(ctx context.Context, q storeprotocol.AuditPageRequest) ([]storeprotocol.AuditEvent, error) {
		return s.AuditAfter(ctx, q.Cursor, q.Limit)
	})
	bindLarge(m, "node-bindings", s.Bindings)
	bind(m, "node-binding", s.AuthoritativeBinding)
	bind(m, "register-worker", func(ctx context.Context, q storeprotocol.WorkerRegisterRequest) (storeprotocol.Worker, error) {
		return s.RegisterWorker(ctx, q.ID, q.KeyHash)
	})
	bind(m, "revoke-worker", func(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.Worker, error) {
		return s.RevokeWorker(ctx, q.Key)
	})
	bind(m, "lookup-worker", func(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.Worker, error) {
		return s.LookupWorker(ctx, q.Key)
	})
	bind(m, "create-worker-invite", func(ctx context.Context, q storeprotocol.WorkerInviteCreateRequest) (struct{}, error) {
		return struct{}{}, s.CreateWorkerInvite(ctx, q.Actor, q.Spec)
	})
	bind(m, "redeem-worker-invite", func(ctx context.Context, q storeprotocol.WorkerInviteRedeemRequest) (storeprotocol.Worker, error) {
		return s.RedeemWorkerInvite(ctx, q.ID, q.TokenHash, q.KeyHash, q.SignPub)
	})
	bindLarge(m, "publish-worker-certificate", func(ctx context.Context, q storeprotocol.WorkerCertPublishRequest) ([]byte, error) {
		return s.PublishWorkerCertificate(ctx, q.ID, q.TokenHash, q.KeyHash, q.Certificate)
	})
	bind(m, "bind-worker-sign-key", func(ctx context.Context, q storeprotocol.WorkerSignBindRequest) (struct{}, error) {
		return struct{}{}, s.BindWorkerSignKey(ctx, q.ID, q.SignPub)
	})
	bind(m, "worker-sign-key", func(ctx context.Context, q storeprotocol.LookupRequest) ([]byte, error) {
		return s.WorkerSignKey(ctx, q.Key)
	})

	bind(m, "create-invite", func(ctx context.Context, q storeprotocol.InviteCreateRequest) (struct{}, error) {
		return struct{}{}, s.CreateExecutorInvite(ctx, q.Actor, q.Spec)
	})
	bind(m, "redeem-invite", func(ctx context.Context, q storeprotocol.InviteRedeemRequest) (storeprotocol.Executor, error) {
		return s.RedeemExecutorInvite(ctx, q.ID, q.TokenHash, q.KeyHash)
	})
	bindLarge(m, "publish-certificate", func(ctx context.Context, q storeprotocol.CertPublishRequest) ([]byte, error) {
		return s.PublishExecutorCertificate(ctx, q.ID, q.TokenHash, q.KeyHash, q.Certificate)
	})
}

func bindPolicy(m *http.ServeMux, s policyStore) {
	bind(m, "evaluate-execution", s.EvaluateExecution)
	bindLarge(m, "access-directory", s.AccessDirectory)
	bindLarge(m, "executor-directory", s.ExecutorDirectory)
	bindLarge(m, "execution-policy", s.ExecutionPolicy)
	bind(m, "change-executor-profile", s.ChangeExecutorProfile)
	bind(m, "change-policy-grant", s.ChangePolicyGrant)
	bind(m, "change-policy-delegation", s.ChangePolicyDelegation)
	bindLarge(m, "agent-executor-access", s.AgentExecutorAccess)
	bind(m, "set-agent-executor-access", s.SetAgentExecutorAccess)
}

func bindChat(m *http.ServeMux, s chatStore) {
	bindLarge(m, "read-agent-events", s.ReadAgentEvents)
	bindLarge(m, "message-page", s.MessagePage)
	// Product chat: Unix / trusted Center only; never on NetworkHandler.
	bind(m, "create-workspace", func(ctx context.Context, q storeprotocol.ChatWorkspaceCreateRequest) (storeprotocol.Workspace, error) {
		return s.CreateWorkspace(ctx, q.Owner, q.ID)
	})
	bind(m, "list-workspaces", func(ctx context.Context, q storeprotocol.ChatOwnerRequest) ([]storeprotocol.Workspace, error) {
		return s.ListWorkspaces(ctx, q.Owner)
	})
	bind(m, "llm-profiles", s.Profiles)
	bind(m, "create-agent", func(ctx context.Context, q storeprotocol.ChatAgentCreateRequest) (storeprotocol.Agent, error) {
		return s.CreateAgentWithProfile(ctx, q)
	})
	bind(m, "list-agents", func(ctx context.Context, q storeprotocol.ChatAgentListRequest) ([]storeprotocol.Agent, error) {
		return s.ListAgents(ctx, q.Owner, q.WorkspaceID)
	})
	bindLarge(m, "append-message", func(ctx context.Context, q storeprotocol.ChatAppendRequest) (storeprotocol.ChatMessage, error) {
		return s.AppendMessage(ctx, q.Owner, q.Message)
	})
	bindLarge(m, "list-messages", func(ctx context.Context, q storeprotocol.ChatMessageListRequest) ([]storeprotocol.ChatMessage, error) {
		return s.ListMessages(ctx, q.Owner, q.WorkspaceID, q.AgentID, q.Limit)
	})
	bind(m, "record-tool-call", func(ctx context.Context, q storeprotocol.ToolCallRecordRequest) (struct{}, error) {
		return s.RecordToolCall(ctx, q.Origin, q.Call)
	})
	bind(m, "list-tool-calls", func(ctx context.Context, q storeprotocol.ChatMessageListRequest) ([]storeprotocol.ToolCall, error) {
		return s.ListToolCalls(ctx, q.Owner, storeprotocol.ChatRef{WorkspaceID: q.WorkspaceID, AgentID: q.AgentID})
	})
	bind(m, "archived-agents", s.ArchivedAgents)
	bind(m, "agent-lifecycle", s.ChangeLifecycle)
	bind(m, "next-inbox", s.NextInbox)
	bind(m, "acknowledge-inbox", s.AcknowledgeInbox)
	bind(m, "resolve-agent-scope", s.ResolveAgentScope)
	bind(m, "resolve-workspace-context", func(ctx context.Context, q storeprotocol.ChatAgentListRequest) (storeprotocol.WorkspaceContextRoute, error) {
		return s.ResolveWorkspaceContext(ctx, q.Owner, q.WorkspaceID)
	})
	bind(m, "resolve-agent-owner", func(ctx context.Context, q storeprotocol.AgentOwnerLookupRequest) (centerpolicy.Subject, error) {
		return s.ResolveAgentOwner(ctx, q.Ref, q.WorkerID)
	})
	bind(m, "image-access", s.ImageAccess)
	bind(m, "workspace-access", func(ctx context.Context, q storeprotocol.LookupRequest) (centerprotocol.WorkspaceAccess, error) {
		return s.WorkspaceAccess(ctx, q.Key)
	})
	bind(m, "handoff-workspace", s.HandoffWorkspace)
}

func bindJobs(m *http.ServeMux, s jobStore) {
	bind(m, "list-ready-executors", s.ListReadyExecutors)
	bindLarge(m, "submit-sealed-job", s.SubmitSealedJob)
	// Sealed content / logs: Unix / trusted Center only; never on NetworkHandler.
	bindLarge(m, "put-sealed", func(ctx context.Context, q storeprotocol.SealedPutRequest) (struct{}, error) {
		return struct{}{}, s.PutSealed(ctx, q.ID, q.Envelope)
	})
	bindLarge(m, "get-sealed", func(ctx context.Context, q storeprotocol.LookupRequest) (centersecret.Envelope, error) {
		return s.GetSealed(ctx, q.Key)
	})
	bind(m, "list-jobs-for-user", s.ListJobsForUser)
	bind(m, "jobs-for-agent", s.JobsForAgent)
	bind(m, "executors-for-agent", s.ExecutorsForAgent)
	bindLarge(m, "publish-job-output", s.PublishJobOutput)
	bind(m, "read-agent-job", s.ReadAgentJob)
	bind(m, "cancel-active-jobs", s.CancelActiveJobs)
	bind(m, "cancel-agent-job", func(ctx context.Context, q storeprotocol.CancelAgentJobRequest) (storeprotocol.Job, error) {
		return s.CancelAgentJob(ctx, q.Scope, q.ID)
	})
}

type callerKey struct{}

// NetworkHandler exposes dispatch only, with session ownership bound to the
// client certificate rather than a forwarded header or a body claim. Entries
// in peers are configured independently; a URI maps to one distinct Center.
func NetworkHandler(s storeprotocol.Dispatch, peers map[string]string) http.Handler {
	ids := make(map[string]string, len(peers))
	for uri, id := range peers {
		ids[uri] = id
	}
	m := dispatchRoutes(s)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := ids[centerservicetls.PeerID(r)]
		if id == "" {
			writeError(w, storeprotocol.ErrFenced)
			return
		}
		m.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, id)))
	})
}

func dispatchRoutes(s storeprotocol.Dispatch) *http.ServeMux {
	m := http.NewServeMux()
	bind(m, "attach", func(ctx context.Context, q storeprotocol.AttachRequest) (storeprotocol.Session, error) {
		return s.Attach(ctx, q.Executor, q.Center)
	})
	bind(m, "detach", func(ctx context.Context, q storeprotocol.Session) (struct{}, error) {
		return struct{}{}, s.Detach(ctx, q)
	})
	bind(m, "expire", func(ctx context.Context, q struct{}) (int, error) { return s.Expire(ctx) })
	bind(m, "job", func(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.Job, error) {
		return s.Job(ctx, q.Key)
	})
	bind(m, "heartbeat", s.Heartbeat)
	bind(m, "prepare-dispatch", s.PrepareDispatch)
	bind(m, "acknowledge", func(ctx context.Context, q storeprotocol.DispatchRequest) (storeprotocol.Job, error) {
		return s.Acknowledge(ctx, q.Session, q.JobID, q.DispatchID)
	})
	bind(m, "mark-unknown", func(ctx context.Context, q storeprotocol.DispatchRequest) (storeprotocol.Job, error) {
		return s.MarkUnknown(ctx, q.Session, q.JobID, q.DispatchID)
	})
	bind(m, "finish", func(ctx context.Context, q storeprotocol.DispatchRequest) (storeprotocol.Job, error) {
		return s.Finish(ctx, q.Session, q.JobID, q.DispatchID, q.Result)
	})
	return m
}

func bind[Q, R any](m *http.ServeMux, op string, fn func(context.Context, Q) (R, error)) {
	bindSized(m, op, 4096, fn)
}

func bindLarge[Q, R any](m *http.ServeMux, op string, fn func(context.Context, Q) (R, error)) {
	bindSized(m, op, 1<<20, fn)
}

func bindSized[Q, R any](m *http.ServeMux, op string, max int64, fn func(context.Context, Q) (R, error)) {
	m.HandleFunc("POST "+storeprotocol.PathPrefix+op, func(w http.ResponseWriter, r *http.Request) {
		var q Q
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, max))
		d.DisallowUnknownFields()
		// A pointer distinguishes JSON null from the zero value of a request.
		ptr := &q
		if err := d.Decode(&ptr); err != nil || ptr == nil || d.Decode(new(any)) != io.EOF {
			writeError(w, storeprotocol.ErrInvalid)
			return
		}
		if center, _ := r.Context().Value(callerKey{}).(string); center != "" && !owns(center, q) {
			writeError(w, storeprotocol.ErrFenced)
			return
		}
		out, err := fn(r.Context(), q)
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}

func writeError(w http.ResponseWriter, err error) {
	status, failure := storeprotocol.FailureFor(err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(failure)
}

func owns(center string, q any) bool {
	switch x := q.(type) {
	case storeprotocol.ReadyExecutorsRequest:
		return x.CenterID == center
	case storeprotocol.AttachRequest:
		return x.Center == center
	case storeprotocol.Session:
		return x.CenterID == center
	case storeprotocol.DispatchRequest:
		return x.Session.CenterID == center
	case storeprotocol.JobSpec, storeprotocol.LookupRequest, struct{}:
		return true // These are cluster-wide dispatch operations, not admin.
	default:
		return false
	}
}
