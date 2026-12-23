// Package centerstoreunix adapts the Store contract over a private Unix socket.
// It is a same-host development service: access to the socket grants trusted
// Center service authority. Never expose this handler on a TCP listener.
package centerstoreunix

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/centerstore"
)

type Store interface {
	centerstore.Registry
	centerstore.Dispatch
}

type lookup struct{ Key string }
type registration struct{ Actor, ID, Name string }
type auditPage struct {
	Cursor uint64
	Limit  int
}
type attach struct{ Executor, Center string }
type pending struct {
	Session centerstore.Session
	Limit   int
}
type dispatch struct {
	Session           centerstore.Session
	JobID, DispatchID string
	Result            centerstore.Result
}

// Handler must be served only on a private Unix socket, using Listen.
func Handler(s Store) http.Handler {
	m := dispatchRoutes(s)
	bind(m, "register", func(ctx context.Context, q registration) (centerstore.Executor, error) {
		return s.RegisterExecutor(ctx, q.Actor, q.ID, q.Name)
	})
	bind(m, "revoke", func(ctx context.Context, q registration) (centerstore.Executor, error) {
		return s.RevokeExecutor(ctx, q.Actor, q.ID)
	})
	bind(m, "deregister", func(ctx context.Context, q registration) (centerstore.Executor, error) {
		return s.DeregisterExecutor(ctx, q.Actor, q.ID)
	})
	bind(m, "lookup", func(ctx context.Context, q lookup) (centerstore.Executor, error) { return s.LookupExecutor(ctx, q.Key) })
	bind(m, "resolve", func(ctx context.Context, q lookup) (centerstore.Executor, error) {
		return s.ResolveExecutor(ctx, q.Key)
	})
	bind(m, "audit", func(ctx context.Context, q auditPage) ([]centerstore.AuditEvent, error) {
		return s.AuditAfter(ctx, q.Cursor, q.Limit)
	})
	if auth, ok := s.(centeridentity.Registry); ok {
		bind(m, "node-binding", auth.Binding)
	}
	if policy, ok := s.(centerpolicy.Authority); ok {
		bind(m, "evaluate-execution", policy.EvaluateExecution)
	}
	if enroll, ok := s.(centerstore.Enrollment); ok {
		bind(m, "create-invite", func(ctx context.Context, q inviteCreate) (struct{}, error) {
			return struct{}{}, enroll.CreateExecutorInvite(ctx, q.Actor, q.Spec)
		})
		bind(m, "redeem-invite", func(ctx context.Context, q inviteRedeem) (centerstore.Executor, error) {
			return enroll.RedeemExecutorInvite(ctx, q.ID, q.TokenHash, q.KeyHash)
		})
		bindLarge(m, "publish-certificate", func(ctx context.Context, q certPublish) ([]byte, error) {
			return enroll.PublishExecutorCertificate(ctx, q.ID, q.TokenHash, q.KeyHash, q.Certificate)
		})
	}
	if pol, ok := s.(interface {
		ReplacePolicy(context.Context, uint64, []centerstore.Grant) (uint64, error)
	}); ok {
		// Management only: never mounted by NetworkHandler / dispatchRoutes.
		bindLarge(m, "replace-policy", func(ctx context.Context, q policyReplace) (uint64, error) {
			return pol.ReplacePolicy(ctx, q.Previous, q.Grants)
		})
	}
	if chat, ok := s.(centerstore.Chat); ok {
		// Product chat: Unix / trusted Center only; never on NetworkHandler.
		bind(m, "create-workspace", func(ctx context.Context, q chatWorkspaceCreate) (centerstore.Workspace, error) {
			return chat.CreateWorkspace(ctx, q.Owner, q.ID)
		})
		bind(m, "list-workspaces", func(ctx context.Context, q chatOwner) ([]centerstore.Workspace, error) {
			return chat.ListWorkspaces(ctx, q.Owner)
		})
		bind(m, "create-agent", func(ctx context.Context, q chatAgentCreate) (centerstore.Agent, error) {
			return chat.CreateAgent(ctx, q.Owner, q.WorkspaceID, q.AgentID, q.Name)
		})
		bind(m, "list-agents", func(ctx context.Context, q chatAgentList) ([]centerstore.Agent, error) {
			return chat.ListAgents(ctx, q.Owner, q.WorkspaceID)
		})
		bindLarge(m, "append-message", func(ctx context.Context, q chatAppend) (centerstore.ChatMessage, error) {
			return chat.AppendMessage(ctx, q.Owner, q.Message)
		})
		bindLarge(m, "list-messages", func(ctx context.Context, q chatMessageList) ([]centerstore.ChatMessage, error) {
			return chat.ListMessages(ctx, q.Owner, q.WorkspaceID, q.AgentID, q.Limit)
		})
	}
	if history, ok := s.(centerstore.ToolHistory); ok {
		bind(m, "record-tool-call", func(ctx context.Context, q toolCallRecord) (struct{}, error) {
			return history.RecordToolCall(ctx, q.Origin, q.Call)
		})
		bind(m, "list-tool-calls", func(ctx context.Context, q chatMessageList) ([]centerstore.ToolCall, error) {
			return history.ListToolCalls(ctx, q.Owner, centerstore.ChatRef{WorkspaceID: q.WorkspaceID, AgentID: q.AgentID})
		})
	}
	if workers, ok := s.(centerstore.Workers); ok {
		bind(m, "register-worker", func(ctx context.Context, q workerRegister) (centerstore.Worker, error) {
			return workers.RegisterWorker(ctx, q.ID, q.KeyHash)
		})
		bind(m, "revoke-worker", func(ctx context.Context, q lookup) (centerstore.Worker, error) {
			return workers.RevokeWorker(ctx, q.Key)
		})
		bind(m, "lookup-worker", func(ctx context.Context, q lookup) (centerstore.Worker, error) {
			return workers.LookupWorker(ctx, q.Key)
		})
	}
	if ws, ok := s.(interface {
		CreateWorkerInvite(context.Context, string, centerstore.WorkerInvitationSpec) error
		RedeemWorkerInvite(context.Context, string, [32]byte, [32]byte, ed25519.PublicKey) (centerstore.Worker, error)
		PublishWorkerCertificate(context.Context, string, [32]byte, [32]byte, []byte) ([]byte, error)
		BindWorkerSignKey(context.Context, string, ed25519.PublicKey) error
		WorkerSignKey(context.Context, string) (ed25519.PublicKey, error)
	}); ok {
		bind(m, "create-worker-invite", func(ctx context.Context, q workerInviteCreate) (struct{}, error) {
			return struct{}{}, ws.CreateWorkerInvite(ctx, q.Actor, q.Spec)
		})
		bind(m, "redeem-worker-invite", func(ctx context.Context, q workerInviteRedeem) (centerstore.Worker, error) {
			return ws.RedeemWorkerInvite(ctx, q.ID, q.TokenHash, q.KeyHash, q.SignPub)
		})
		bindLarge(m, "publish-worker-certificate", func(ctx context.Context, q workerCertPublish) ([]byte, error) {
			return ws.PublishWorkerCertificate(ctx, q.ID, q.TokenHash, q.KeyHash, q.Certificate)
		})
		bind(m, "bind-worker-sign-key", func(ctx context.Context, q workerSignBind) (struct{}, error) {
			return struct{}{}, ws.BindWorkerSignKey(ctx, q.ID, q.SignPub)
		})
		bind(m, "worker-sign-key", func(ctx context.Context, q lookup) ([]byte, error) {
			return ws.WorkerSignKey(ctx, q.Key)
		})
	}
	if envelopes, ok := s.(centerstore.Envelopes); ok {
		// Opaque job envelopes: Unix / trusted Center only; never on NetworkHandler.
		bindLarge(m, "put-envelope", func(ctx context.Context, q envelopePut) (struct{}, error) {
			return struct{}{}, envelopes.PutEnvelope(ctx, q.JobID, q.Raw)
		})
		bindLarge(m, "get-envelope", func(ctx context.Context, q lookup) ([]byte, error) {
			return envelopes.GetEnvelope(ctx, q.Key)
		})
	}
	if submit, ok := s.(centerstore.SealedJobSubmitter); ok {
		bindLarge(m, "submit-sealed-job", submit.SubmitSealedJob)
	}
	if sealed, ok := s.(centerstore.SealedObjects); ok {
		// Sealed content / logs: Unix / trusted Center only; never on NetworkHandler.
		bindLarge(m, "put-sealed", func(ctx context.Context, q sealedPut) (struct{}, error) {
			return struct{}{}, sealed.PutSealed(ctx, q.ID, q.Envelope)
		})
		bindLarge(m, "get-sealed", func(ctx context.Context, q lookup) (centersecret.Envelope, error) {
			return sealed.GetSealed(ctx, q.Key)
		})
	}
	if list, ok := s.(interface {
		ListJobsForUser(context.Context, centerpolicy.Subject) ([]centerstore.Job, error)
	}); ok {
		bind(m, "list-jobs-for-user", func(ctx context.Context, q jobsForUser) ([]centerstore.Job, error) {
			return list.ListJobsForUser(ctx, q.User)
		})
	}
	if jobs, ok := s.(centerstore.JobTools); ok {
		bind(m, "jobs-for-agent", jobs.JobsForAgent)
		bind(m, "executors-for-agent", jobs.ExecutorsForAgent)
		bindLarge(m, "publish-job-output", jobs.PublishJobOutput)
		bind(m, "read-agent-job", jobs.ReadAgentJob)
		bind(m, "cancel-agent-job", func(ctx context.Context, q cancelAgentJob) (centerstore.Job, error) {
			return jobs.CancelAgentJob(ctx, q.Scope, q.ID)
		})
	}
	if chat, ok := s.(centerstore.InboxQueue); ok {
		bind(m, "next-inbox", chat.NextInbox)
		bind(m, "acknowledge-inbox", chat.AcknowledgeInbox)
		bind(m, "resolve-agent-scope", chat.ResolveAgentScope)
		bind(m, "resolve-workspace-context", func(ctx context.Context, q chatAgentList) (centerstore.WorkspaceContextRoute, error) {
			return chat.ResolveWorkspaceContext(ctx, q.Owner, q.WorkspaceID)
		})
		bind(m, "resolve-agent-owner", func(ctx context.Context, q agentOwnerLookup) (centerpolicy.Subject, error) {
			return chat.ResolveAgentOwner(ctx, q.Ref, q.WorkerID)
		})
	}
	if workspaces, ok := s.(interface {
		WorkspaceAccess(context.Context, string) (centerprotocol.WorkspaceAccess, error)
		HandoffWorkspace(context.Context, centerprotocol.WorkspaceHandoff) (struct{}, error)
	}); ok {
		bind(m, "workspace-access", func(ctx context.Context, q lookup) (centerprotocol.WorkspaceAccess, error) {
			return workspaces.WorkspaceAccess(ctx, q.Key)
		})
		bind(m, "handoff-workspace", workspaces.HandoffWorkspace)
	}
	if routes, ok := s.(interface {
		ApplyNodeRoutes(context.Context, centeridentity.RouteSnapshot) (struct{}, error)
	}); ok {
		bindLarge(m, "apply-node-routes", routes.ApplyNodeRoutes)
	}

	return m
}

type agentOwnerLookup struct {
	Ref      centerstore.ChatRef
	WorkerID string
}

type toolCallRecord struct {
	Origin centerstore.ChatOrigin
	Call   centerstore.ToolCallUpdate
}

type cancelAgentJob struct {
	Scope centerstore.JobScope
	ID    string
}

type inviteCreate struct {
	Actor string
	Spec  centerstore.InvitationSpec
}
type inviteRedeem struct {
	ID        string
	TokenHash [32]byte
	KeyHash   [32]byte
}
type certPublish struct {
	ID          string
	TokenHash   [32]byte
	KeyHash     [32]byte
	Certificate []byte
}
type policyReplace struct {
	Previous uint64
	Grants   []centerstore.Grant
}

type chatOwner struct {
	Owner centerpolicy.Subject
}
type chatWorkspaceCreate struct {
	Owner centerpolicy.Subject
	ID    string
}
type chatAgentCreate struct {
	Owner                      centerpolicy.Subject
	WorkspaceID, AgentID, Name string
}
type chatAgentList struct {
	Owner       centerpolicy.Subject
	WorkspaceID string
}
type chatAppend struct {
	Owner   centerpolicy.Subject
	Message centerstore.ChatMessage
}
type chatMessageList struct {
	Owner                centerpolicy.Subject
	WorkspaceID, AgentID string
	Limit                int
}

type workerRegister struct {
	ID      string
	KeyHash [32]byte
}
type workerInviteCreate struct {
	Actor string
	Spec  centerstore.WorkerInvitationSpec
}
type workerInviteRedeem struct {
	ID        string
	TokenHash [32]byte
	KeyHash   [32]byte
	SignPub   ed25519.PublicKey
}
type workerCertPublish struct {
	ID          string
	TokenHash   [32]byte
	KeyHash     [32]byte
	Certificate []byte
}
type workerSignBind struct {
	ID      string
	SignPub ed25519.PublicKey
}

type envelopePut struct {
	JobID string
	Raw   []byte
}

type sealedPut struct {
	ID       string
	Envelope centersecret.Envelope
}

type jobsForUser struct {
	User centerpolicy.Subject
}

type callerKey struct{}

// NetworkHandler exposes dispatch only, with session ownership bound to the
// client certificate rather than a forwarded header or a body claim. Entries
// in peers are configured independently; a URI maps to one distinct Center.
func NetworkHandler(s centerstore.Dispatch, peers map[string]string) http.Handler {
	ids := make(map[string]string, len(peers))
	for uri, id := range peers {
		ids[uri] = id
	}
	m := dispatchRoutes(s)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := ids[centerservicetls.PeerID(r)]
		if id == "" {
			writeError(w, centerstore.ErrFenced)
			return
		}
		m.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, id)))
	})
}

func dispatchRoutes(s centerstore.Dispatch) *http.ServeMux {
	m := http.NewServeMux()
	bind(m, "attach", func(ctx context.Context, q attach) (centerstore.Session, error) {
		return s.Attach(ctx, q.Executor, q.Center)
	})
	bind(m, "detach", func(ctx context.Context, q centerstore.Session) (struct{}, error) {
		return struct{}{}, s.Detach(ctx, q)
	})
	bind(m, "expire", func(ctx context.Context, q struct{}) (int, error) { return s.Expire(ctx) })
	bind(m, "submit", s.Submit)
	bind(m, "job", func(ctx context.Context, q lookup) (centerstore.Job, error) { return s.Job(ctx, q.Key) })
	bind(m, "pending", func(ctx context.Context, q pending) ([]centerstore.Job, error) {
		return s.PendingFor(ctx, q.Session, q.Limit)
	})
	bind(m, "claim", func(ctx context.Context, q dispatch) (centerstore.Job, error) {
		return s.Claim(ctx, q.Session, q.JobID, q.DispatchID)
	})
	bind(m, "check-offer", func(ctx context.Context, q dispatch) (struct{}, error) {
		return struct{}{}, s.CheckOffer(ctx, q.Session, q.JobID, q.DispatchID)
	})
	bind(m, "acknowledge", func(ctx context.Context, q dispatch) (centerstore.Job, error) {
		return s.Acknowledge(ctx, q.Session, q.JobID, q.DispatchID)
	})
	bind(m, "mark-unknown", func(ctx context.Context, q dispatch) (centerstore.Job, error) {
		return s.MarkUnknown(ctx, q.Session, q.JobID, q.DispatchID)
	})
	bind(m, "finish", func(ctx context.Context, q dispatch) (centerstore.Job, error) {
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
	m.HandleFunc("POST /v1/"+op, func(w http.ResponseWriter, r *http.Request) {
		var q Q
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, max))
		d.DisallowUnknownFields()
		// A pointer distinguishes JSON null from the zero value of a request.
		ptr := &q
		if err := d.Decode(&ptr); err != nil || ptr == nil || d.Decode(new(any)) != io.EOF {
			writeError(w, centerstore.ErrInvalid)
			return
		}
		if center, _ := r.Context().Value(callerKey{}).(string); center != "" && !owns(center, q) {
			writeError(w, centerstore.ErrFenced)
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

var codes = []struct {
	Err    error
	Code   string
	Status int
}{
	{centerstore.ErrInvalid, "invalid", http.StatusBadRequest},
	{centerstore.ErrFenced, "fenced", http.StatusForbidden},
	{centerstore.ErrNotFound, "not_found", http.StatusNotFound},
	{centerstore.ErrConflict, "conflict", http.StatusConflict},
	{centerstore.ErrUnavailable, "unavailable", http.StatusServiceUnavailable},
}

type failure struct {
	Code string `json:"code"`
}

func writeError(w http.ResponseWriter, err error) {
	for _, c := range codes {
		if errors.Is(err, c.Err) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.Status)
			_ = json.NewEncoder(w).Encode(failure{Code: c.Code})
			return
		}
	}
	writeError(w, centerstore.ErrUnavailable)
}

func owns(center string, q any) bool {
	switch x := q.(type) {
	case attach:
		return x.Center == center
	case centerstore.Session:
		return x.CenterID == center
	case pending:
		return x.Session.CenterID == center
	case dispatch:
		return x.Session.CenterID == center
	case centerstore.JobSpec, lookup, struct{}:
		return true // These are cluster-wide dispatch operations, not admin.
	default:
		return false
	}
}
