package storeclient

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type Client struct {
	metrics rpcMetrics
	http    *http.Client
	base    string
}

var _ storeprotocol.Dispatch = (*Client)(nil)
var _ centerprotocol.AgentEventSource = (*Client)(nil)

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

func call[R, Q any](ctx context.Context, c *Client, op string, q Q) (out R, err error) {
	start := time.Now()
	defer func() {
		elapsed := time.Since(start)
		c.metrics.observe(op, elapsed, err)
		if total, _ := ctx.Value(requestElapsedKey{}).(*atomic.Int64); total != nil {
			total.Add(int64(elapsed))
		}
	}()
	if err := ctx.Err(); err != nil {
		return out, err
	}
	body, err := json.Marshal(q)
	if err != nil {
		return out, fmt.Errorf("%w: encode store request", storeprotocol.ErrInvalid)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+storeprotocol.PathPrefix+op, bytes.NewReader(body))
	if err != nil {
		return out, storeprotocol.ErrInvalid
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		return out, fmt.Errorf("%w: %v", storeprotocol.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	const maxReply = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(data) > maxReply {
		return out, storeprotocol.ErrUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		var f storeprotocol.Failure
		if json.Unmarshal(data, &f) == nil {
			return out, f.ErrorForStatus(resp.StatusCode)
		}
		return out, storeprotocol.ErrUnavailable
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, storeprotocol.ErrUnavailable
	}
	return out, nil
}

func (c *Client) RegisterExecutor(ctx context.Context, a, id, name string) (storeprotocol.Executor, error) {
	return call[storeprotocol.Executor](ctx, c, "register", storeprotocol.RegistrationRequest{Actor: a, ID: id, Name: name})
}

func (c *Client) RevokeExecutor(ctx context.Context, a, id string) (storeprotocol.Executor, error) {
	return call[storeprotocol.Executor](ctx, c, "revoke", storeprotocol.RegistrationRequest{Actor: a, ID: id})
}

func (c *Client) DeregisterExecutor(ctx context.Context, a, id string) (storeprotocol.Executor, error) {
	return call[storeprotocol.Executor](ctx, c, "deregister", storeprotocol.RegistrationRequest{Actor: a, ID: id})
}

func (c *Client) LookupExecutor(ctx context.Context, id string) (storeprotocol.Executor, error) {
	return call[storeprotocol.Executor](ctx, c, "lookup", storeprotocol.LookupRequest{Key: id})
}

func (c *Client) ResolveExecutor(ctx context.Context, name string) (storeprotocol.Executor, error) {
	return call[storeprotocol.Executor](ctx, c, "resolve", storeprotocol.LookupRequest{Key: name})
}

func (c *Client) AuditAfter(ctx context.Context, cursor uint64, limit int) ([]storeprotocol.AuditEvent, error) {
	return call[[]storeprotocol.AuditEvent](ctx, c, "audit", storeprotocol.AuditPageRequest{Cursor: cursor, Limit: limit})
}

func (c *Client) Attach(ctx context.Context, node, center string) (storeprotocol.Session, error) {
	return call[storeprotocol.Session](ctx, c, "attach", storeprotocol.AttachRequest{Executor: node, Center: center})
}

func (c *Client) SubmitSealedJob(ctx context.Context, q storeprotocol.SealedJobSubmission) (storeprotocol.Job, error) {
	return call[storeprotocol.Job](ctx, c, "submit-sealed-job", q)
}

func (c *Client) Job(ctx context.Context, id string) (storeprotocol.Job, error) {
	return call[storeprotocol.Job](ctx, c, "job", storeprotocol.LookupRequest{Key: id})
}

func (c *Client) RecordToolCall(ctx context.Context, origin storeprotocol.ChatOrigin, q storeprotocol.ToolCallUpdate) (struct{}, error) {
	return call[struct{}](ctx, c, "record-tool-call", storeprotocol.ToolCallRecordRequest{Origin: origin, Call: q})
}

func (c *Client) ListToolCalls(ctx context.Context, owner centerpolicy.Subject, ref storeprotocol.ChatRef) ([]storeprotocol.ToolCall, error) {
	return call[[]storeprotocol.ToolCall](ctx, c, "list-tool-calls", storeprotocol.ChatMessageListRequest{Owner: owner, WorkspaceID: ref.WorkspaceID, AgentID: ref.AgentID})
}

func (c *Client) JobsForAgent(ctx context.Context, q storeprotocol.AgentJobsRequest) (storeprotocol.JobPage, error) {
	return call[storeprotocol.JobPage](ctx, c, "jobs-for-agent", q)
}

func (c *Client) ExecutorsForAgent(ctx context.Context, scope storeprotocol.JobScope) ([]storeprotocol.AvailableExecutor, error) {
	return call[[]storeprotocol.AvailableExecutor](ctx, c, "executors-for-agent", scope)
}

func (c *Client) CancelActiveJobs(ctx context.Context, scope storeprotocol.JobScope) (storeprotocol.CancelSummary, error) {
	return call[storeprotocol.CancelSummary](ctx, c, "cancel-active-jobs", scope)
}

func (c *Client) CancelAgentJob(ctx context.Context, scope storeprotocol.JobScope, id string) (storeprotocol.Job, error) {
	return call[storeprotocol.Job](ctx, c, "cancel-agent-job", storeprotocol.CancelAgentJobRequest{Scope: scope, ID: id})
}

func (c *Client) PublishJobOutput(ctx context.Context, q storeprotocol.JobOutputUpdate) (struct{}, error) {
	return call[struct{}](ctx, c, "publish-job-output", q)
}

func (c *Client) ReadAgentJob(ctx context.Context, q storeprotocol.JobReadRequest) (storeprotocol.JobRead, error) {
	return call[storeprotocol.JobRead](ctx, c, "read-agent-job", q)
}

func (c *Client) NextInbox(ctx context.Context, q storeprotocol.InboxRequest) ([]storeprotocol.InboxDelivery, error) {
	return call[[]storeprotocol.InboxDelivery](ctx, c, "next-inbox", q)
}

func (c *Client) AcknowledgeInbox(ctx context.Context, q storeprotocol.InboxReceipt) (struct{}, error) {
	return call[struct{}](ctx, c, "acknowledge-inbox", q)
}

func (c *Client) ResolveWorkspaceContext(ctx context.Context, owner centerpolicy.Subject, id string) (storeprotocol.WorkspaceContextRoute, error) {
	return call[storeprotocol.WorkspaceContextRoute](ctx, c, "resolve-workspace-context", storeprotocol.ChatAgentListRequest{Owner: owner, WorkspaceID: id})
}

func (c *Client) ResolveAgentOwner(ctx context.Context, ref storeprotocol.ChatRef, workerID string) (centerpolicy.Subject, error) {
	return call[centerpolicy.Subject](ctx, c, "resolve-agent-owner", storeprotocol.AgentOwnerLookupRequest{Ref: ref, WorkerID: workerID})
}

func (c *Client) ResolveAgentScope(ctx context.Context, q storeprotocol.ChatOrigin) (storeprotocol.JobScope, error) {
	return call[storeprotocol.JobScope](ctx, c, "resolve-agent-scope", q)
}

func (c *Client) PrepareDispatch(ctx context.Context, q storeprotocol.DispatchRequest) (storeprotocol.PreparedDispatch, error) {
	return call[storeprotocol.PreparedDispatch](ctx, c, "prepare-dispatch", q)
}

func (c *Client) Heartbeat(ctx context.Context, q storeprotocol.DispatchRequest) (struct{}, error) {
	return call[struct{}](ctx, c, "heartbeat", q)
}
func (c *Client) Acknowledge(ctx context.Context, s storeprotocol.Session, job, id string) (storeprotocol.Job, error) {
	return call[storeprotocol.Job](ctx, c, "acknowledge", storeprotocol.DispatchRequest{Session: s, JobID: job, DispatchID: id})
}

func (c *Client) MarkUnknown(ctx context.Context, s storeprotocol.Session, job, id string) (storeprotocol.Job, error) {
	return call[storeprotocol.Job](ctx, c, "mark-unknown", storeprotocol.DispatchRequest{Session: s, JobID: job, DispatchID: id})
}

func (c *Client) Finish(ctx context.Context, s storeprotocol.Session, job, id string, r storeprotocol.Result) (storeprotocol.Job, error) {
	return call[storeprotocol.Job](ctx, c, "finish", storeprotocol.DispatchRequest{Session: s, JobID: job, DispatchID: id, Result: r})
}

func (c *Client) Detach(ctx context.Context, s storeprotocol.Session) error {
	_, err := call[struct{}](ctx, c, "detach", s)
	return err
}

func (c *Client) Expire(ctx context.Context) (int, error) {
	return call[int](ctx, c, "expire", struct{}{})
}

// NetworkClient exposes only the dispatch contract over authenticated HTTPS.
func NetworkClient(base string, h *http.Client) (storeprotocol.Dispatch, error) {
	u, err := centerservicetls.Origin(base)
	if err != nil || h == nil {
		return nil, storeprotocol.ErrInvalid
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

func (c *Client) Bindings(ctx context.Context, nodes []centeridentity.Node) ([]centeridentity.Binding, error) {
	return call[[]centeridentity.Binding](ctx, c, "node-bindings", nodes)
}

func (c *Client) Binding(ctx context.Context, node centeridentity.Node) (centeridentity.Binding, error) {
	return call[centeridentity.Binding](ctx, c, "node-binding", node)
}

func (c *Client) EvaluateExecution(ctx context.Context, r centerpolicy.Request) (centerpolicy.Evaluation, error) {
	return call[centerpolicy.Evaluation](ctx, c, "evaluate-execution", r)
}

func (c *Client) CreateExecutorInvite(ctx context.Context, actor string, spec storeprotocol.InvitationSpec) error {
	_, err := call[struct{}](ctx, c, "create-invite", storeprotocol.InviteCreateRequest{Actor: actor, Spec: spec})
	return err
}

func (c *Client) RedeemExecutorInvite(ctx context.Context, id string, tokenHash, keyHash [32]byte) (storeprotocol.Executor, error) {
	return call[storeprotocol.Executor](ctx, c, "redeem-invite", storeprotocol.InviteRedeemRequest{ID: id, TokenHash: tokenHash, KeyHash: keyHash})
}

func (c *Client) PublishExecutorCertificate(ctx context.Context, id string, tokenHash, keyHash [32]byte, cert []byte) ([]byte, error) {
	return call[[]byte](ctx, c, "publish-certificate", storeprotocol.CertPublishRequest{ID: id, TokenHash: tokenHash, KeyHash: keyHash, Certificate: cert})
}

func (c *Client) ExecutionPolicy(ctx context.Context, q storeprotocol.ExecutionPolicyRequest) (storeprotocol.ExecutionPolicy, error) {
	return call[storeprotocol.ExecutionPolicy](ctx, c, "execution-policy", q)
}

func (c *Client) ChangeExecutorProfile(ctx context.Context, q storeprotocol.ExecutorProfileUpdate) (uint64, error) {
	return call[uint64](ctx, c, "change-executor-profile", q)
}

func (c *Client) ChangePolicyGrant(ctx context.Context, q storeprotocol.PolicyGrantChange) (uint64, error) {
	return call[uint64](ctx, c, "change-policy-grant", q)
}

func (c *Client) ChangePolicyDelegation(ctx context.Context, q storeprotocol.PolicyDelegationChange) (uint64, error) {
	return call[uint64](ctx, c, "change-policy-delegation", q)
}

func (c *Client) AgentExecutorAccess(ctx context.Context, q storeprotocol.AgentExecutorAccessRequest) ([]storeprotocol.AgentExecutorPermission, error) {
	return call[[]storeprotocol.AgentExecutorPermission](ctx, c, "agent-executor-access", q)
}

func (c *Client) SetAgentExecutorAccess(ctx context.Context, q storeprotocol.AgentExecutorAccessUpdate) (storeprotocol.AgentExecutorPermission, error) {
	return call[storeprotocol.AgentExecutorPermission](ctx, c, "set-agent-executor-access", q)
}

func (c *Client) CreateWorkspace(ctx context.Context, owner centerpolicy.Subject, id string) (storeprotocol.Workspace, error) {
	return call[storeprotocol.Workspace](ctx, c, "create-workspace", storeprotocol.ChatWorkspaceCreateRequest{Owner: owner, ID: id})
}

func (c *Client) ListWorkspaces(ctx context.Context, owner centerpolicy.Subject) ([]storeprotocol.Workspace, error) {
	return call[[]storeprotocol.Workspace](ctx, c, "list-workspaces", storeprotocol.ChatOwnerRequest{Owner: owner})
}

func (c *Client) Profiles(ctx context.Context, q storeprotocol.ProfileQuery) (storeprotocol.ProfileResult, error) {
	return call[storeprotocol.ProfileResult](ctx, c, "llm-profiles", q)
}
func (c *Client) CreateAgentWithProfile(ctx context.Context, q storeprotocol.ChatAgentCreateRequest) (storeprotocol.Agent, error) {
	return call[storeprotocol.Agent](ctx, c, "create-agent", q)
}
func (c *Client) CreateAgent(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID, name string) (storeprotocol.Agent, error) {
	return call[storeprotocol.Agent](ctx, c, "create-agent", storeprotocol.ChatAgentCreateRequest{Owner: owner, WorkspaceID: workspaceID, AgentID: agentID, Name: name})
}

func (c *Client) ListAgents(ctx context.Context, owner centerpolicy.Subject, workspaceID string) ([]storeprotocol.Agent, error) {
	return call[[]storeprotocol.Agent](ctx, c, "list-agents", storeprotocol.ChatAgentListRequest{Owner: owner, WorkspaceID: workspaceID})
}

func (c *Client) AppendMessage(ctx context.Context, owner centerpolicy.Subject, msg storeprotocol.ChatMessage) (storeprotocol.ChatMessage, error) {
	return call[storeprotocol.ChatMessage](ctx, c, "append-message", storeprotocol.ChatAppendRequest{Owner: owner, Message: msg})
}

func (c *Client) ReadAgentEvents(ctx context.Context, q centerprotocol.AgentEventsRequest) (centerprotocol.AgentEvents, error) {
	events, err := call[centerprotocol.AgentEvents](ctx, c, "read-agent-events", q)
	return events, storeprotocol.AgentEventsError(err)
}

func (c *Client) MessagePage(ctx context.Context, q storeprotocol.ChatMessageListRequest) (storeprotocol.ChatPage, error) {
	return call[storeprotocol.ChatPage](ctx, c, "message-page", q)
}

func (c *Client) ListMessages(ctx context.Context, owner centerpolicy.Subject, workspaceID, agentID string, limit int) ([]storeprotocol.ChatMessage, error) {
	return call[[]storeprotocol.ChatMessage](ctx, c, "list-messages", storeprotocol.ChatMessageListRequest{Owner: owner, WorkspaceID: workspaceID, AgentID: agentID, Limit: limit})
}

func (c *Client) RegisterWorker(ctx context.Context, id string, keyHash [32]byte) (storeprotocol.Worker, error) {
	return call[storeprotocol.Worker](ctx, c, "register-worker", storeprotocol.WorkerRegisterRequest{ID: id, KeyHash: keyHash})
}

func (c *Client) RevokeWorker(ctx context.Context, id string) (storeprotocol.Worker, error) {
	return call[storeprotocol.Worker](ctx, c, "revoke-worker", storeprotocol.LookupRequest{Key: id})
}

func (c *Client) LookupWorker(ctx context.Context, id string) (storeprotocol.Worker, error) {
	return call[storeprotocol.Worker](ctx, c, "lookup-worker", storeprotocol.LookupRequest{Key: id})
}

func (c *Client) CreateWorkerInvite(ctx context.Context, actor string, spec storeprotocol.WorkerInvitationSpec) error {
	_, err := call[struct{}](ctx, c, "create-worker-invite", storeprotocol.WorkerInviteCreateRequest{Actor: actor, Spec: spec})
	return err
}

func (c *Client) RedeemWorkerInvite(ctx context.Context, id string, tokenHash, keyHash [32]byte, signPub ed25519.PublicKey) (storeprotocol.Worker, error) {
	return call[storeprotocol.Worker](ctx, c, "redeem-worker-invite", storeprotocol.WorkerInviteRedeemRequest{ID: id, TokenHash: tokenHash, KeyHash: keyHash, SignPub: signPub})
}

func (c *Client) PublishWorkerCertificate(ctx context.Context, id string, tokenHash, keyHash [32]byte, cert []byte) ([]byte, error) {
	return call[[]byte](ctx, c, "publish-worker-certificate", storeprotocol.WorkerCertPublishRequest{ID: id, TokenHash: tokenHash, KeyHash: keyHash, Certificate: cert})
}

func (c *Client) BindWorkerSignKey(ctx context.Context, id string, signPub ed25519.PublicKey) error {
	_, err := call[struct{}](ctx, c, "bind-worker-sign-key", storeprotocol.WorkerSignBindRequest{ID: id, SignPub: signPub})
	return err
}

func (c *Client) WorkerSignKey(ctx context.Context, id string) (ed25519.PublicKey, error) {
	raw, err := call[[]byte](ctx, c, "worker-sign-key", storeprotocol.LookupRequest{Key: id})
	return ed25519.PublicKey(raw), err
}

func (c *Client) PutSealed(ctx context.Context, id string, env centersecret.Envelope) error {
	_, err := call[struct{}](ctx, c, "put-sealed", storeprotocol.SealedPutRequest{ID: id, Envelope: env})
	return err
}

func (c *Client) GetSealed(ctx context.Context, id string) (centersecret.Envelope, error) {
	return call[centersecret.Envelope](ctx, c, "get-sealed", storeprotocol.LookupRequest{Key: id})
}

func (c *Client) ListJobsForUser(ctx context.Context, q storeprotocol.JobsForUserRequest) (storeprotocol.JobPage, error) {
	return call[storeprotocol.JobPage](ctx, c, "list-jobs-for-user", q)
}

func (c *Client) WorkspaceAccess(ctx context.Context, id string) (centerprotocol.WorkspaceAccess, error) {
	return call[centerprotocol.WorkspaceAccess](ctx, c, "workspace-access", storeprotocol.LookupRequest{Key: id})
}

func (c *Client) HandoffWorkspace(ctx context.Context, q centerprotocol.WorkspaceHandoff) error {
	_, err := call[struct{}](ctx, c, "handoff-workspace", q)
	return err
}

func (c *Client) EnrollNode(ctx context.Context, q storeprotocol.EnrollNodeRequest) error {
	_, err := call[struct{}](ctx, c, "enroll-node", q)
	return err
}

func (c *Client) RevokeNode(ctx context.Context, q storeprotocol.RevokeNodeRequest) error {
	_, err := call[struct{}](ctx, c, "revoke-node", q)
	return err
}

func (c *Client) WorkerExecutors(ctx context.Context, origin storeprotocol.ChatOrigin) ([]storeprotocol.AvailableExecutor, error) {
	return call[[]storeprotocol.AvailableExecutor](ctx, c, "worker-executors", origin)
}

func (c *Client) ListReadyExecutors(ctx context.Context, q storeprotocol.ReadyExecutorsRequest) (storeprotocol.ReadyExecutorsPage, error) {
	return call[storeprotocol.ReadyExecutorsPage](ctx, c, "list-ready-executors", q)
}

func (c *Client) ImageAccess(ctx context.Context, q centerprotocol.ImageScope) (centerprotocol.ImageAccess, error) {
	return call[centerprotocol.ImageAccess](ctx, c, "image-access", q)
}

func (c *Client) ExecutorDirectory(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.ExecutorDirectoryPage, error) {
	return call[storeprotocol.ExecutorDirectoryPage](ctx, c, "executor-directory", q)
}

func (c *Client) AccessDirectory(ctx context.Context, q storeprotocol.LookupRequest) (storeprotocol.AccessDirectoryPage, error) {
	return call[storeprotocol.AccessDirectoryPage](ctx, c, "access-directory", q)
}

func (c *Client) Usage(ctx context.Context, q storeprotocol.UsageQuery) (storeprotocol.UsageReport, error) {
	return call[storeprotocol.UsageReport](ctx, c, "usage", q)
}
func (c *Client) Budget(ctx context.Context, q storeprotocol.BudgetQuery) (storeprotocol.BudgetView, error) {
	return call[storeprotocol.BudgetView](ctx, c, "budget", q)
}

func (c *Client) ArchivedAgents(ctx context.Context, q storeprotocol.ArchiveQuery) (storeprotocol.ArchivePage, error) {
	return call[storeprotocol.ArchivePage](ctx, c, "archived-agents", q)
}

func (c *Client) ChangeLifecycle(ctx context.Context, q storeprotocol.LifecycleRequest) (storeprotocol.Agent, error) {
	return call[storeprotocol.Agent](ctx, c, "agent-lifecycle", q)
}
