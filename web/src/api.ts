import type { ImageKey, ImageRef, SealedImages } from './imageBundle'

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
  images?: ImageRef
  id: string
  workspace_id: string
  agent_id: string
  kind: 'user' | 'assistant' | 'system'
  text: string
  at: string
  author?: Session
  from_agent?: string
  delivery?: 'pending' | 'delivered'
  workspace_seq?: number
}

async function request(path: string, init?: RequestInit): Promise<Response> {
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
  return res
}

async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await request(path, init)
  if (res.status === 204) {
    return undefined as T
  }
  return (await res.json()) as T
}

export type Login = Session & { admin: boolean }

export async function fetchSession(signal?: AbortSignal): Promise<Login> {
  const res = await request('/v1/session', { signal })
  return { ...await res.json(), admin: res.headers.get('X-Zeroloop-Admin') === 'true' }
}

export type RuntimeStatus = {
  center_id: string
  center: {
    stream_online: boolean
    stream_connections: number
    events_received: number
    executor_connections: number
    worker_relays: number
    chat_streams: number
    active_dispatches: number
  }
  event_bus: { published: number; dropped: number; subscribers: number } | null
  node_checks: { batches: number; max_us: number; unavailable_disconnects: number; invalid_disconnects: number }
  store_rpc: Record<string, { calls: number; errors: number; not_found: number; total_us: number; max_us: number }>
}

export function fetchStatus(signal: AbortSignal): Promise<RuntimeStatus> {
  return api('/v1/admin/status', { signal })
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

export type AgentExecutorPermission = {
  online: boolean
  environment?: string
  purpose?: string
  expires_at?: string
  policy_revision: number
  executor_id: string
  executor_name: string
  operation: string
  enabled: boolean
}

function executorAccessPath(workspaceId: string, agentId: string): string {
  return `/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/executor-access`
}

export function listAgentExecutorAccess(workspaceId: string, agentId: string, signal?: AbortSignal): Promise<AgentExecutorPermission[]> {
  return api(executorAccessPath(workspaceId, agentId), { signal })
}

export function setAgentExecutorAccess(
  workspaceId: string, agentId: string, permission: AgentExecutorPermission, enabled: boolean, minutes = 0, revokeAll = false,
): Promise<AgentExecutorPermission> {
  return api(executorAccessPath(workspaceId, agentId), {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ executor_id: permission.executor_id, operation: permission.operation, enabled, duration_minutes: minutes, revoke_all: revokeAll, expected: permission.policy_revision }),
  })
}

export type ChatPage = { messages: ChatMessage[]; next: number; received_through: number }

export function listMessages(workspaceId: string, agentId: string, after: number | 'latest', signal?: AbortSignal): Promise<ChatPage> {
  return api(
    `/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/messages?after=${after}`,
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
  job_output_bytes?: number
}

export function listToolCalls(workspaceId: string, agentId: string, signal?: AbortSignal): Promise<ToolCall[]> {
  return api(`/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/tool-calls`, { signal })
}

export function compactAgent(ws: string, agent: string, signal: AbortSignal) {
  return api<{ status: 'accepted' | 'empty' }>(`/v1/workspaces/${encodeURIComponent(ws)}/agents/${encodeURIComponent(agent)}/compact`, {
    method: 'POST', signal, headers: { 'Content-Type': 'application/json' }, body: '{}',
  })
}

export async function getImageViewer(ws: string, agent: string, signal: AbortSignal): Promise<string> {
  const { viewer } = await api<{ viewer: string }>(`/v1/workspaces/${encodeURIComponent(ws)}/agents/${encodeURIComponent(agent)}/image-config`, { signal, cache: 'no-store' })
  const url = new URL(viewer)
  if (url.protocol !== 'https:' || url.origin !== viewer || url.hostname === location.hostname) throw new Error('Invalid Viewer origin.')
  return viewer
}

export async function getImageKey(viewer: string, ws: string, agent: string, id: string, count: number, signal: AbortSignal): Promise<ImageKey> {
  const res = await fetch(`${viewer}/v1/image-keys`, {
    method: 'POST', signal, cache: 'no-store', credentials: 'include', redirect: 'error', referrerPolicy: 'no-referrer',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ scope: { workspace_id: ws, agent_id: agent, id }, count, format: 4 }),
  })
  if (res.status === 401) throw new Error('Sign in to Viewer in a new tab, then retry sending.')
  if (!res.ok) throw new Error('Viewer could not issue an image key. Check your session and workspace permissions.')
  return res.json()
}

export function postMessage(workspaceId: string, agentId: string, id: string, images: SealedImages, signal?: AbortSignal): Promise<ChatMessage> {
  return api(
    `/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/messages`,
    {
      method: 'POST',
      signal,
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ id, ref: images.ref, sealed: images.sealed }),
    },
  )
}

export type Job = {
  executor_environment?: string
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

export type JobPage = { jobs: Job[]; next?: string }

export function listJobs(filters: Record<string, string>, after?: string, signal?: AbortSignal): Promise<JobPage> {
  const query = new URLSearchParams(filters)
  if (after) query.set('after', after)
  return api('/v1/jobs?' + query, { signal })
}

export function getJob(id: string, signal?: AbortSignal): Promise<Job> {
  return api(`/v1/jobs/${encodeURIComponent(id)}`, { signal })
}

export type OwnerJobDetails = {
  executor_environment?: string
  state: string
  content_ref?: string
  logs_ref?: string
  exit_code?: number
  snapshot_bytes?: number
  preview_viewer_url?: string
  input_viewer_url?: string
  viewer_url?: string
}

export function getOwnerJobDetails(workspace: string, agent: string, job: string, signal?: AbortSignal): Promise<OwnerJobDetails> {
  const [ws, aid, id] = [workspace, agent, job].map(encodeURIComponent)
  return api(`/v1/workspaces/${ws}/agents/${aid}/jobs/${id}`, { signal })
}

export type ExecutorDelegation = {
  revision?: number
  user: Session
  workspace_id: string
  executor_id: string
  operation: string
}

export type ExecutionGrant = {
  revision?: number
  request: {
    User: Session
    WorkspaceID: string
    AgentID: string
    ExecutorID: string
    Operation: string
  }
  user_allows: boolean
  agent_allows: boolean
  executor_allows: boolean
}

export type ExecutorProfile = { environment: string; purpose: string; revision: number }

export function saveExecutorProfile(executorID: string, profile: ExecutorProfile) {
  return api('/v1/admin/policy/executor-profile', {
    method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ executor_id: executorID, ...profile }),
  })
}

export type ExecutionPolicy = { profiles?: Record<string, ExecutorProfile>; next?: number; revision: number; grants: ExecutionGrant[]; delegations: ExecutorDelegation[] }
export type PolicyEntry = { kind: 'grant'; value: ExecutionGrant } | { kind: 'delegation'; value: ExecutorDelegation }

export function getExecutionPolicy(filters: Record<string, string>, after: number, signal?: AbortSignal): Promise<ExecutionPolicy> {
  const query = new URLSearchParams(filters)
  if (after) query.set('after', String(after))
  return api('/v1/admin/policy?' + query, { signal })
}

export function changeExecutionPolicy(action: 'create' | 'update' | 'delete', entry: PolicyEntry, expected?: number): Promise<{ revision: number }> {
  return api(`/v1/admin/policy/${entry.kind}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ action, expected, [entry.kind]: entry.value }),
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

export type MessageContent = { text: string; images: string[] }

export async function readViewerMessage(url: string, signal: AbortSignal): Promise<MessageContent | null> {
  const response = await fetch(url + '?format=json', {
    signal, credentials: 'include', redirect: 'error', cache: 'no-store', referrerPolicy: 'no-referrer',
  })
  if (response.status === 401) return null
  if (!response.ok) throw new Error('Message unavailable')
  const content = await response.json()
  if (typeof content?.text !== 'string' || !Array.isArray(content.images) || content.images.length > 4 ||
      !content.images.every((src: unknown) => typeof src === 'string' && /^data:image\/(png|jpeg);base64,/.test(src))) {
    throw new Error('Invalid message content')
  }
  return { text: content.text, images: content.images }
}
