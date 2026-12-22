export type Session = {
  Issuer: string
  ID: string
}

export type Workspace = {
  id: string
  owner: Session
  created_at: string
}

export type Agent = {
  workspace_id: string
  agent_id: string
  name: string
  created_at: string
}

export type ChatMessage = {
  id: string
  workspace_id: string
  agent_id: string
  kind: 'user' | 'assistant'
  text: string
  at: string
  author?: Session
  from_agent?: string
  delivery?: 'pending' | 'delivered'
}

async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    credentials: 'same-origin',
    headers: { Accept: 'application/json', ...(init?.headers ?? {}) },
    ...init,
  })
  if (res.status === 401) {
    window.location.assign('/auth/login')
    throw new Error('login required')
  }
  if (!res.ok) {
    const body = await res.text()
    throw new Error(body.trim() || `${res.status}`)
  }
  if (res.status === 204) {
    return undefined as T
  }
  return (await res.json()) as T
}

export async function fetchSession(): Promise<Session> {
  return api<Session>('/v1/session')
}

export async function logout(): Promise<void> {
  await api<void>('/auth/logout', {
    method: 'POST',
    headers: { Origin: window.location.origin },
  })
  window.location.assign('/auth/login')
}

export function listWorkspaces(signal?: AbortSignal): Promise<Workspace[]> {
  return api('/v1/workspaces', { signal })
}

export function createWorkspace(id: string): Promise<Workspace> {
  return api('/v1/workspaces', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ id }),
  })
}

export function listAgents(workspaceId: string, signal?: AbortSignal): Promise<Agent[]> {
  return api(`/v1/workspaces/${encodeURIComponent(workspaceId)}/agents`, { signal })
}

export type AgentContext = {
  agent_id: string
  model?: string
  input_tokens: number
  output_tokens: number
  total_tokens: number
  cached_tokens?: number
  reasoning_tokens?: number
  context_window?: number
  auto_compact_limit?: number
}

export function listWorkspaceContext(workspaceId: string, signal?: AbortSignal): Promise<AgentContext[]> {
  return api(`/v1/workspaces/${encodeURIComponent(workspaceId)}/context-usage`, { signal })
}

export function createAgent(workspaceId: string, id: string, name: string): Promise<Agent> {
  return api(`/v1/workspaces/${encodeURIComponent(workspaceId)}/agents`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ id, name }),
  })
}

export function listMessages(workspaceId: string, agentId: string, signal?: AbortSignal): Promise<ChatMessage[]> {
  return api(
    `/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/messages`,
    { signal },
  )
}

export type ToolCall = {
  id: string
  name: string
  intent?: string
  state: 'running' | 'completed' | 'failed'
  at: string
  finished_at?: string
  executor_id?: string
  job_id?: string
  recipient?: string
  job_state?: string
  job_exit_code?: number
}

export function listToolCalls(workspaceId: string, agentId: string, signal?: AbortSignal): Promise<ToolCall[]> {
  return api(`/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/tool-calls`, { signal })
}

export function postMessage(workspaceId: string, agentId: string, id: string, text: string, signal?: AbortSignal): Promise<ChatMessage> {
  return api(
    `/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/messages`,
    {
      method: 'POST',
      signal,
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ id, text }),
    },
  )
}

export type WorkerCredentials = {
  id: string
  certificate_pem: string
  key_pem: string
  sign_key_pem: string
}

export type InviteCredentials = {
  ID: string
  Token: string
}

export type Job = {
  spec: {
    id: string
    executor_id: string
    content_ref: string
    authorization: {
      User: Session
      WorkspaceID: string
      AgentID: string
      ExecutorID: string
      Operation: string
    }
  }
  state: string
  dispatch_id?: string
  result: {
    exit_code: number
    logs_ref?: string
  }
  deadline?: string
}

export function listJobs(): Promise<Job[]> {
  return api('/v1/jobs')
}

export function getJob(id: string, signal?: AbortSignal): Promise<Job> {
  return api(`/v1/jobs/${encodeURIComponent(id)}`, { signal })
}

export type OwnerJobDetails = {
  state: string
  content_ref?: string
  logs_ref?: string
  exit_code?: number
}

export function getOwnerJobDetails(workspace: string, agent: string, job: string, signal?: AbortSignal): Promise<OwnerJobDetails> {
  const [ws, aid, id] = [workspace, agent, job].map(encodeURIComponent)
  return api(`/v1/workspaces/${ws}/agents/${aid}/jobs/${id}`, { signal })
}

export function createExecutorInvite(
  executorId: string,
  name: string,
  expiresInSeconds: number,
): Promise<InviteCredentials> {
  return api('/v1/admin/executor/invites', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      executor_id: executorId,
      name,
      expires_in_seconds: expiresInSeconds,
    }),
  })
}

export function replacePolicy(previous: number, grants: unknown[]): Promise<{ revision: number }> {
  return api('/v1/admin/policy', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ previous, grants }),
  })
}

export function createWorkerInvite(workerId: string, expiresInSeconds: number): Promise<InviteCredentials> {
  return api('/v1/admin/worker/invites', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ worker_id: workerId, expires_in_seconds: expiresInSeconds }),
  })
}

export function createWorker(id: string): Promise<WorkerCredentials> {
  return api('/v1/admin/workers', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ id }),
  })
}

export type KeysvcPending = {
  ticket_id: string
  job_id: string
  node_id: string
  actor: string
  logs_ref?: string
  recipient_fp: string
  submitted_at: string
}

export type KeysvcRelease = {
  ticket_id: string
  wrapped_key: string
  approved_by: string
  approved_at: string
  logs_ref?: string
}

export function listKeysvcPending(): Promise<KeysvcPending[]> {
  return api('/v1/admin/keysvc/pending')
}

export function approveKeysvc(ticketId: string): Promise<KeysvcRelease> {
  return api('/v1/admin/keysvc/approve', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ ticket_id: ticketId }),
  })
}

export type AlertEvent = {
  sequence: number
  at: string
  address: string
  action: 'alert' | 'reject' | 'suspend'
  path?: string
  node_id?: string
}

export function listAlerts(): Promise<AlertEvent[]> {
  return api('/v1/admin/alerts')
}
