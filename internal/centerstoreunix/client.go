package centerstoreunix

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/centerstore"
)

type Client struct {
	http *http.Client
	base string
}

var _ Store = (*Client)(nil)

func NewClient(socket string) *Client {
	return &Client{base: "http://store", http: &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       10 * time.Second,
	}}
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

func call[R, Q any](ctx context.Context, c *Client, op string, q Q) (R, error) {
	var out R
	if err := ctx.Err(); err != nil {
		return out, err
	}
	body, err := json.Marshal(q)
	if err != nil {
		return out, fmt.Errorf("%w: encode store request", centerstore.ErrInvalid)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/"+op, bytes.NewReader(body))
	if err != nil {
		return out, centerstore.ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, fmt.Errorf("%w: %v", centerstore.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	const maxReply = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(data) > maxReply {
		return out, centerstore.ErrUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		var f failure
		if json.Unmarshal(data, &f) == nil {
			for _, c := range codes {
				if c.Status == resp.StatusCode && c.Code == f.Code {
					return out, c.Err
				}
			}
		}
		return out, centerstore.ErrUnavailable
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, centerstore.ErrUnavailable
	}
	return out, nil
}

func (c *Client) RegisterExecutor(ctx context.Context, a, id, name string) (centerstore.Executor, error) {
	return call[centerstore.Executor](ctx, c, "register", registration{Actor: a, ID: id, Name: name})
}
func (c *Client) RevokeExecutor(ctx context.Context, a, id string) (centerstore.Executor, error) {
	return call[centerstore.Executor](ctx, c, "revoke", registration{Actor: a, ID: id})
}
func (c *Client) DeregisterExecutor(ctx context.Context, a, id string) (centerstore.Executor, error) {
	return call[centerstore.Executor](ctx, c, "deregister", registration{Actor: a, ID: id})
}
func (c *Client) LookupExecutor(ctx context.Context, id string) (centerstore.Executor, error) {
	return call[centerstore.Executor](ctx, c, "lookup", lookup{id})
}
func (c *Client) ResolveExecutor(ctx context.Context, name string) (centerstore.Executor, error) {
	return call[centerstore.Executor](ctx, c, "resolve", lookup{name})
}
func (c *Client) AuditAfter(ctx context.Context, cursor uint64, limit int) ([]centerstore.AuditEvent, error) {
	return call[[]centerstore.AuditEvent](ctx, c, "audit", auditPage{cursor, limit})
}
func (c *Client) Attach(ctx context.Context, node, center string) (centerstore.Session, error) {
	return call[centerstore.Session](ctx, c, "attach", attach{node, center})
}
func (c *Client) Submit(ctx context.Context, spec centerstore.JobSpec) (centerstore.Job, error) {
	return call[centerstore.Job](ctx, c, "submit", spec)
}
func (c *Client) SubmitSealedJob(ctx context.Context, q centerstore.SealedJobSubmission) (centerstore.Job, error) {
	return call[centerstore.Job](ctx, c, "submit-sealed-job", q)
}
func (c *Client) Job(ctx context.Context, id string) (centerstore.Job, error) {
	return call[centerstore.Job](ctx, c, "job", lookup{id})
}
func (c *Client) RecordToolCall(ctx context.Context, origin centerstore.ChatOrigin, q centerstore.ToolCallUpdate) (struct{}, error) {
	return call[struct{}](ctx, c, "record-tool-call", toolCallRecord{Origin: origin, Call: q})
}

func (c *Client) ListToolCalls(ctx context.Context, owner centerpolicy.Subject, ref centerstore.ChatRef) ([]centerstore.ToolCall, error) {
	return call[[]centerstore.ToolCall](ctx, c, "list-tool-calls", chatMessageList{Owner: owner, WorkspaceID: ref.WorkspaceID, AgentID: ref.AgentID})
}

func (c *Client) JobsForAgent(ctx context.Context, scope centerstore.JobScope) ([]centerstore.Job, error) {
	return call[[]centerstore.Job](ctx, c, "jobs-for-agent", scope)
}
func (c *Client) ExecutorsForAgent(ctx context.Context, scope centerstore.JobScope) ([]centerstore.AvailableExecutor, error) {
	return call[[]centerstore.AvailableExecutor](ctx, c, "executors-for-agent", scope)
}
func (c *Client) CancelAgentJob(ctx context.Context, scope centerstore.JobScope, id string) (centerstore.Job, error) {
	return call[centerstore.Job](ctx, c, "cancel-agent-job", cancelAgentJob{Scope: scope, ID: id})
}
func (c *Client) PublishJobOutput(ctx context.Context, q centerstore.JobOutputUpdate) (struct{}, error) {
	return call[struct{}](ctx, c, "publish-job-output", q)
}
func (c *Client) ReadAgentJob(ctx context.Context, q centerstore.JobReadRequest) (centerstore.JobRead, error) {
	return call[centerstore.JobRead](ctx, c, "read-agent-job", q)
}
func (c *Client) NextInbox(ctx context.Context, q centerstore.InboxRequest) ([]centerstore.InboxDelivery, error) {
	return call[[]centerstore.InboxDelivery](ctx, c, "next-inbox", q)
}
func (c *Client) AcknowledgeInbox(ctx context.Context, q centerstore.InboxReceipt) (struct{}, error) {
	return call[struct{}](ctx, c, "acknowledge-inbox", q)
}
func (c *Client) ResolveWorkspaceContext(ctx context.Context, owner centerpolicy.Subject, id string) (centerstore.WorkspaceContextRoute, error) {
	return call[centerstore.WorkspaceContextRoute](ctx, c, "resolve-workspace-context", chatAgentList{Owner: owner, WorkspaceID: id})
}

func (c *Client) ResolveAgentOwner(ctx context.Context, ref centerstore.ChatRef, workerID string) (centerpolicy.Subject, error) {
	return call[centerpolicy.Subject](ctx, c, "resolve-agent-owner", agentOwnerLookup{Ref: ref, WorkerID: workerID})
}

func (c *Client) ResolveAgentScope(ctx context.Context, q centerstore.ChatOrigin) (centerstore.JobScope, error) {
	return call[centerstore.JobScope](ctx, c, "resolve-agent-scope", q)
}

func (c *Client) PendingFor(ctx context.Context, s centerstore.Session, limit int) ([]centerstore.Job, error) {
	return call[[]centerstore.Job](ctx, c, "pending", pending{s, limit})
}
func (c *Client) Claim(ctx context.Context, s centerstore.Session, job, id string) (centerstore.Job, error) {
	return call[centerstore.Job](ctx, c, "claim", dispatch{Session: s, JobID: job, DispatchID: id})
}
func (c *Client) CheckOffer(ctx context.Context, s centerstore.Session, job, id string) error {
	_, err := call[struct{}](ctx, c, "check-offer", dispatch{Session: s, JobID: job, DispatchID: id})
	return err
}
func (c *Client) Acknowledge(ctx context.Context, s centerstore.Session, job, id string) (centerstore.Job, error) {
	return call[centerstore.Job](ctx, c, "acknowledge", dispatch{Session: s, JobID: job, DispatchID: id})
}
func (c *Client) MarkUnknown(ctx context.Context, s centerstore.Session, job, id string) (centerstore.Job, error) {
	return call[centerstore.Job](ctx, c, "mark-unknown", dispatch{Session: s, JobID: job, DispatchID: id})
}
func (c *Client) Finish(ctx context.Context, s centerstore.Session, job, id string, r centerstore.Result) (centerstore.Job, error) {
	return call[centerstore.Job](ctx, c, "finish", dispatch{Session: s, JobID: job, DispatchID: id, Result: r})
}

func (c *Client) Detach(ctx context.Context, s centerstore.Session) error {
	_, err := call[struct{}](ctx, c, "detach", s)
	return err
}

func (c *Client) Expire(ctx context.Context) (int, error) {
	return call[int](ctx, c, "expire", struct{}{})
}

// NetworkClient exposes only the dispatch contract over authenticated HTTPS.
func NetworkClient(base string, h *http.Client) (centerstore.Dispatch, error) {
	u, err := centerservicetls.Origin(base)
	if err != nil || h == nil {
		return nil, centerstore.ErrInvalid
	}
	return &Client{base: u, http: h}, nil
}

func Connect(socket, network string) (*Client, error) {
	if (socket == "") == (network == "") {
		return nil, fmt.Errorf("configure exactly one Store socket or network config")
	}
	if network == "" {
		return NewClient(socket), nil
	}
	base, client, err := centerservicetls.Dial(network, 10*time.Second)
	if err != nil {
		return nil, err
	}
	return &Client{base: base, http: client}, nil
}

func (c *Client) Binding(ctx context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	return call[centeridentity.Binding](ctx, c, "node-binding", node)
}

func (c *Client) EvaluateExecution(ctx context.Context, r centerpolicy.Request) (centerpolicy.Evaluation, error) {
	return call[centerpolicy.Evaluation](ctx, c, "evaluate-execution", r)
}

func (c *Client) CreateExecutorInvite(ctx context.Context, actor string, spec centerstore.InvitationSpec) error {
	_, err := call[struct{}](ctx, c, "create-invite", inviteCreate{Actor: actor, Spec: spec})
	return err
}

func (c *Client) RedeemExecutorInvite(ctx context.Context, id string, tokenHash, keyHash [32]byte) (centerstore.Executor, error) {
	return call[centerstore.Executor](ctx, c, "redeem-invite", inviteRedeem{ID: id, TokenHash: tokenHash, KeyHash: keyHash})
}

func (c *Client) PublishExecutorCertificate(ctx context.Context, id string, tokenHash, keyHash [32]byte, cert []byte) ([]byte, error) {
	return call[[]byte](ctx, c, "publish-certificate", certPublish{ID: id, TokenHash: tokenHash, KeyHash: keyHash, Certificate: cert})
}

func (c *Client) ReplacePolicy(ctx context.Context, previous uint64, grants []centerstore.Grant) (uint64, error) {
	return call[uint64](ctx, c, "replace-policy", policyReplace{Previous: previous, Grants: grants})
}

func (c *Client) CreateWorkspace(ctx context.Context, owner centerpolicy.Subject, id string) (centerstore.Workspace, error) {
	return call[centerstore.Workspace](ctx, c, "create-workspace", chatWorkspaceCreate{Owner: owner, ID: id})
}

func (c *Client) ListWorkspaces(ctx context.Context, owner centerpolicy.Subject) ([]centerstore.Workspace, error) {
	return call[[]centerstore.Workspace](ctx, c, "list-workspaces", chatOwner{Owner: owner})
}

func (c *Client) CreateAgent(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID, name string) (centerstore.Agent, error) {
	return call[centerstore.Agent](ctx, c, "create-agent", chatAgentCreate{Owner: owner, WorkspaceID: workspaceID, AgentID: agentID, Name: name})
}

func (c *Client) ListAgents(ctx context.Context, owner centerpolicy.Subject, workspaceID string) ([]centerstore.Agent, error) {
	return call[[]centerstore.Agent](ctx, c, "list-agents", chatAgentList{Owner: owner, WorkspaceID: workspaceID})
}

func (c *Client) AppendMessage(ctx context.Context, owner centerpolicy.Subject, msg centerstore.ChatMessage) (centerstore.ChatMessage, error) {
	return call[centerstore.ChatMessage](ctx, c, "append-message", chatAppend{Owner: owner, Message: msg})
}

func (c *Client) ListMessages(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID string, limit int) ([]centerstore.ChatMessage, error) {
	return call[[]centerstore.ChatMessage](ctx, c, "list-messages", chatMessageList{Owner: owner, WorkspaceID: workspaceID, AgentID: agentID, Limit: limit})
}

func (c *Client) RegisterWorker(ctx context.Context, id string, keyHash [32]byte) (centerstore.Worker, error) {
	return call[centerstore.Worker](ctx, c, "register-worker", workerRegister{ID: id, KeyHash: keyHash})
}

func (c *Client) RevokeWorker(ctx context.Context, id string) (centerstore.Worker, error) {
	return call[centerstore.Worker](ctx, c, "revoke-worker", lookup{id})
}

func (c *Client) LookupWorker(ctx context.Context, id string) (centerstore.Worker, error) {
	return call[centerstore.Worker](ctx, c, "lookup-worker", lookup{id})
}

func (c *Client) CreateWorkerInvite(ctx context.Context, actor string, spec centerstore.WorkerInvitationSpec) error {
	_, err := call[struct{}](ctx, c, "create-worker-invite", workerInviteCreate{Actor: actor, Spec: spec})
	return err
}

func (c *Client) RedeemWorkerInvite(ctx context.Context, id string, tokenHash, keyHash [32]byte, signPub ed25519.PublicKey) (centerstore.Worker, error) {
	return call[centerstore.Worker](ctx, c, "redeem-worker-invite", workerInviteRedeem{ID: id, TokenHash: tokenHash, KeyHash: keyHash, SignPub: signPub})
}

func (c *Client) PublishWorkerCertificate(ctx context.Context, id string, tokenHash, keyHash [32]byte, cert []byte) ([]byte, error) {
	return call[[]byte](ctx, c, "publish-worker-certificate", workerCertPublish{ID: id, TokenHash: tokenHash, KeyHash: keyHash, Certificate: cert})
}

func (c *Client) BindWorkerSignKey(ctx context.Context, id string, signPub ed25519.PublicKey) error {
	_, err := call[struct{}](ctx, c, "bind-worker-sign-key", workerSignBind{ID: id, SignPub: signPub})
	return err
}

func (c *Client) WorkerSignKey(ctx context.Context, id string) (ed25519.PublicKey, error) {
	raw, err := call[[]byte](ctx, c, "worker-sign-key", lookup{id})
	return ed25519.PublicKey(raw), err
}

func (c *Client) PutEnvelope(ctx context.Context, jobID string, raw []byte) error {
	_, err := call[struct{}](ctx, c, "put-envelope", envelopePut{JobID: jobID, Raw: raw})
	return err
}

func (c *Client) GetEnvelope(ctx context.Context, jobID string) ([]byte, error) {
	return call[[]byte](ctx, c, "get-envelope", lookup{jobID})
}

func (c *Client) PutSealed(ctx context.Context, id string, env centersecret.Envelope) error {
	_, err := call[struct{}](ctx, c, "put-sealed", sealedPut{ID: id, Envelope: env})
	return err
}

func (c *Client) GetSealed(ctx context.Context, id string) (centersecret.Envelope, error) {
	return call[centersecret.Envelope](ctx, c, "get-sealed", lookup{id})
}

func (c *Client) ListJobsForUser(ctx context.Context, user centerpolicy.Subject) ([]centerstore.Job, error) {
	return call[[]centerstore.Job](ctx, c, "list-jobs-for-user", jobsForUser{User: user})
}

func (c *Client) WorkspaceAccess(ctx context.Context, id string) (centerprotocol.WorkspaceAccess, error) {
	return call[centerprotocol.WorkspaceAccess](ctx, c, "workspace-access", lookup{Key: id})
}

func (c *Client) HandoffWorkspace(ctx context.Context, q centerprotocol.WorkspaceHandoff) error {
	_, err := call[struct{}](ctx, c, "handoff-workspace", q)
	return err
}

func (c *Client) ApplyNodeRoutes(ctx context.Context, q centeridentity.RouteSnapshot) error {
	_, err := call[struct{}](ctx, c, "apply-node-routes", q)
	return err
}
