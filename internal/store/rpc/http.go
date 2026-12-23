// Package centerstoreunix adapts the Store contract over a private Unix socket.
// It is a same-host development service: access to the socket grants trusted
// Center service authority. Never expose this handler on a TCP listener.
package rpc

import (
	"context"
	"crypto/ed25519"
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

type Store interface {
	storeprotocol.Registry
	storeprotocol.Dispatch
}

// Handler must be served only on a private Unix socket, using Listen.
func Handler(s Store) http.Handler {
	m := dispatchRoutes(s)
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
	if auth, ok := s.(centeridentity.Registry); ok {
		bind(m, "node-binding", auth.Binding)
	}
	if policy, ok := s.(centerpolicy.Authority); ok {
		bind(m, "evaluate-execution", policy.EvaluateExecution)
	}
	if enroll, ok := s.(storeprotocol.Enrollment); ok {
		bind(m, "create-invite", func(ctx context.Context, q storeprotocol.InviteCreateRequest) (struct{}, error) {
			return struct{}{}, enroll.CreateExecutorInvite(ctx, q.Actor, q.Spec)
		})
		bind(m, "redeem-invite", func(ctx context.Context, q storeprotocol.InviteRedeemRequest) (storeprotocol.Executor, error) {
			return enroll.RedeemExecutorInvite(ctx, q.ID, q.TokenHash, q.KeyHash)
		})
		bindLarge(m, "publish-certificate", func(ctx context.Context, q storeprotocol.CertPublishRequest) ([]byte, error) {
			return enroll.PublishExecutorCertificate(ctx, q.ID, q.TokenHash, q.KeyHash, q.Certificate)
		})
	}
	if pol, ok := s.(interface {
		ChangePolicyGrant(context.Context, storeprotocol.PolicyGrantChange) (uint64, error)
		ChangePolicyDelegation(context.Context, storeprotocol.PolicyDelegationChange) (uint64, error)
		ExecutionPolicy(context.Context, storeprotocol.ExecutionPolicyRequest) (storeprotocol.ExecutionPolicy, error)
	}); ok {
		bindLarge(m, "execution-policy", pol.ExecutionPolicy)
		bind(m, "change-policy-grant", pol.ChangePolicyGrant)
		bind(m, "change-policy-delegation", pol.ChangePolicyDelegation)
	}
	if access, ok := s.(interface {
		AgentExecutorAccess(context.Context, storeprotocol.AgentExecutorAccessRequest) ([]storeprotocol.AgentExecutorPermission, error)
		SetAgentExecutorAccess(context.Context, storeprotocol.AgentExecutorAccessUpdate) (storeprotocol.AgentExecutorPermission, error)
	}); ok {
		bindLarge(m, "agent-executor-access", access.AgentExecutorAccess)
		bind(m, "set-agent-executor-access", access.SetAgentExecutorAccess)
	}
	if chat, ok := s.(storeprotocol.Chat); ok {
		// Product chat: Unix / trusted Center only; never on NetworkHandler.
		bind(m, "create-workspace", func(ctx context.Context, q storeprotocol.ChatWorkspaceCreateRequest) (storeprotocol.Workspace, error) {
			return chat.CreateWorkspace(ctx, q.Owner, q.ID)
		})
		bind(m, "list-workspaces", func(ctx context.Context, q storeprotocol.ChatOwnerRequest) ([]storeprotocol.Workspace, error) {
			return chat.ListWorkspaces(ctx, q.Owner)
		})
		bind(m, "create-agent", func(ctx context.Context, q storeprotocol.ChatAgentCreateRequest) (storeprotocol.Agent, error) {
			return chat.CreateAgent(ctx, q.Owner, q.WorkspaceID, q.AgentID, q.Name)
		})
		bind(m, "list-agents", func(ctx context.Context, q storeprotocol.ChatAgentListRequest) ([]storeprotocol.Agent, error) {
			return chat.ListAgents(ctx, q.Owner, q.WorkspaceID)
		})
		bindLarge(m, "append-message", func(ctx context.Context, q storeprotocol.ChatAppendRequest) (storeprotocol.ChatMessage, error) {
			return chat.AppendMessage(ctx, q.Owner, q.Message)
		})
		bindLarge(m, "list-messages", func(ctx context.Context, q storeprotocol.ChatMessageListRequest) ([]storeprotocol.ChatMessage, error) {
			return chat.ListMessages(ctx, q.Owner, q.WorkspaceID, q.AgentID, q.Limit)
		})
	}
	if history, ok := s.(storeprotocol.ToolHistory); ok {
		bind(m, "record-tool-call", func(ctx context.Context, q storeprotocol.ToolCallRecordRequest) (struct{}, error) {
			return history.RecordToolCall(ctx, q.Origin, q.Call)
		})
		bind(m, "list-tool-calls", func(ctx context.Context, q storeprotocol.ChatMessageListRequest) ([]storeprotocol.ToolCall, error) {
			return history.ListToolCalls(ctx, q.Owner, storeprotocol.ChatRef{WorkspaceID: q.WorkspaceID, AgentID: q.AgentID})
		})
	}
	if workers, ok := s.(storeprotocol.Workers); ok {
		bind(m, "register-worker", func(ctx context.Context, q storeprotocol.WorkerRegisterRequest) (storeprotocol.Worker, error) {
			return workers.RegisterWorker(ctx, q.ID, q.KeyHash)
		})
		bind(m, "revoke-worker", func(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.Worker, error) {
			return workers.RevokeWorker(ctx, q.Key)
		})
		bind(m, "lookup-worker", func(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.Worker, error) {
			return workers.LookupWorker(ctx, q.Key)
		})
	}
	if ws, ok := s.(interface {
		CreateWorkerInvite(context.Context, string, storeprotocol.WorkerInvitationSpec) error
		RedeemWorkerInvite(context.Context, string, [32]byte, [32]byte, ed25519.PublicKey) (storeprotocol.Worker, error)
		PublishWorkerCertificate(context.Context, string, [32]byte, [32]byte, []byte) ([]byte, error)
		BindWorkerSignKey(context.Context, string, ed25519.PublicKey) error
		WorkerSignKey(context.Context, string) (ed25519.PublicKey, error)
	}); ok {
		bind(m, "create-worker-invite", func(ctx context.Context, q storeprotocol.WorkerInviteCreateRequest) (struct{}, error) {
			return struct{}{}, ws.CreateWorkerInvite(ctx, q.Actor, q.Spec)
		})
		bind(m, "redeem-worker-invite", func(ctx context.Context, q storeprotocol.WorkerInviteRedeemRequest) (storeprotocol.Worker, error) {
			return ws.RedeemWorkerInvite(ctx, q.ID, q.TokenHash, q.KeyHash, q.SignPub)
		})
		bindLarge(m, "publish-worker-certificate", func(ctx context.Context, q storeprotocol.WorkerCertPublishRequest) ([]byte, error) {
			return ws.PublishWorkerCertificate(ctx, q.ID, q.TokenHash, q.KeyHash, q.Certificate)
		})
		bind(m, "bind-worker-sign-key", func(ctx context.Context, q storeprotocol.WorkerSignBindRequest) (struct{}, error) {
			return struct{}{}, ws.BindWorkerSignKey(ctx, q.ID, q.SignPub)
		})
		bind(m, "worker-sign-key", func(ctx context.Context, q storeprotocol.LookupRequest) ([]byte, error) {
			return ws.WorkerSignKey(ctx, q.Key)
		})
	}
	if envelopes, ok := s.(storeprotocol.Envelopes); ok {
		// Opaque job envelopes: Unix / trusted Center only; never on NetworkHandler.
		bindLarge(m, "put-envelope", func(ctx context.Context, q storeprotocol.EnvelopePutRequest) (struct{}, error) {
			return struct{}{}, envelopes.PutEnvelope(ctx, q.JobID, q.Raw)
		})
		bindLarge(m, "get-envelope", func(ctx context.Context, q storeprotocol.LookupRequest) ([]byte, error) {
			return envelopes.GetEnvelope(ctx, q.Key)
		})
	}
	if submit, ok := s.(storeprotocol.SealedJobSubmitter); ok {
		bindLarge(m, "submit-sealed-job", submit.SubmitSealedJob)
	}
	if sealed, ok := s.(storeprotocol.SealedObjects); ok {
		// Sealed content / logs: Unix / trusted Center only; never on NetworkHandler.
		bindLarge(m, "put-sealed", func(ctx context.Context, q storeprotocol.SealedPutRequest) (struct{}, error) {
			return struct{}{}, sealed.PutSealed(ctx, q.ID, q.Envelope)
		})
		bindLarge(m, "get-sealed", func(ctx context.Context, q storeprotocol.LookupRequest) (centersecret.Envelope, error) {
			return sealed.GetSealed(ctx, q.Key)
		})
	}
	if list, ok := s.(interface {
		ListJobsForUser(context.Context, storeprotocol.JobsForUserRequest) (storeprotocol.JobPage, error)
	}); ok {
		bind(m, "list-jobs-for-user", list.ListJobsForUser)
	}
	if jobs, ok := s.(storeprotocol.JobTools); ok {
		bind(m, "jobs-for-agent", jobs.JobsForAgent)
		bind(m, "executors-for-agent", jobs.ExecutorsForAgent)
		bindLarge(m, "publish-job-output", jobs.PublishJobOutput)
		bind(m, "read-agent-job", jobs.ReadAgentJob)
		bind(m, "cancel-agent-job", func(ctx context.Context, q storeprotocol.CancelAgentJobRequest) (storeprotocol.Job, error) {
			return jobs.CancelAgentJob(ctx, q.Scope, q.ID)
		})
	}
	if chat, ok := s.(storeprotocol.InboxQueue); ok {
		bind(m, "next-inbox", chat.NextInbox)
		bind(m, "acknowledge-inbox", chat.AcknowledgeInbox)
		bind(m, "resolve-agent-scope", chat.ResolveAgentScope)
		bind(m, "resolve-workspace-context", func(ctx context.Context, q storeprotocol.ChatAgentListRequest) (storeprotocol.WorkspaceContextRoute, error) {
			return chat.ResolveWorkspaceContext(ctx, q.Owner, q.WorkspaceID)
		})
		bind(m, "resolve-agent-owner", func(ctx context.Context, q storeprotocol.AgentOwnerLookupRequest) (centerpolicy.Subject, error) {
			return chat.ResolveAgentOwner(ctx, q.Ref, q.WorkerID)
		})
	}
	if workspaces, ok := s.(interface {
		WorkspaceAccess(context.Context, string) (centerprotocol.WorkspaceAccess, error)
		HandoffWorkspace(context.Context, centerprotocol.WorkspaceHandoff) (struct{}, error)
	}); ok {
		bind(m, "workspace-access", func(ctx context.Context, q storeprotocol.LookupRequest) (centerprotocol.WorkspaceAccess, error) {
			return workspaces.WorkspaceAccess(ctx, q.Key)
		})
		bind(m, "handoff-workspace", workspaces.HandoffWorkspace)
	}
	if routes, ok := s.(interface {
		ApplyNodeRoute(context.Context, centeridentity.RouteChange) (struct{}, error)
	}); ok {
		bind(m, "apply-node-route", routes.ApplyNodeRoute)
	}

	return m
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
	bind(m, "submit", s.Submit)
	bind(m, "job", func(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.Job, error) {
		return s.Job(ctx, q.Key)
	})
	bind(m, "pending", func(ctx context.Context, q storeprotocol.PendingRequest) ([]storeprotocol.Job, error) {
		return s.PendingFor(ctx, q.Session, q.Limit)
	})
	bind(m, "claim", func(ctx context.Context, q storeprotocol.DispatchRequest) (storeprotocol.Job, error) {
		return s.Claim(ctx, q.Session, q.JobID, q.DispatchID)
	})
	bind(m, "check-offer", func(ctx context.Context, q storeprotocol.DispatchRequest) (struct{}, error) {
		return struct{}{}, s.CheckOffer(ctx, q.Session, q.JobID, q.DispatchID)
	})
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
	case storeprotocol.AttachRequest:
		return x.Center == center
	case storeprotocol.Session:
		return x.CenterID == center
	case storeprotocol.PendingRequest:
		return x.Session.CenterID == center
	case storeprotocol.DispatchRequest:
		return x.Session.CenterID == center
	case storeprotocol.JobSpec, storeprotocol.LookupRequest, struct{}:
		return true // These are cluster-wide dispatch operations, not admin.
	default:
		return false
	}
}
