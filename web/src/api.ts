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

export function listWorkspaces(): Promise<Workspace[]> {
  return api('/v1/workspaces')
}

export function createWorkspace(id: string): Promise<Workspace> {
  return api('/v1/workspaces', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ id }),
  })
}

export function listAgents(workspaceId: string): Promise<Agent[]> {
  return api(`/v1/workspaces/${encodeURIComponent(workspaceId)}/agents`)
}

export function createAgent(workspaceId: string, id: string, name: string): Promise<Agent> {
  return api(`/v1/workspaces/${encodeURIComponent(workspaceId)}/agents`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ id, name }),
  })
}

export function listMessages(workspaceId: string, agentId: string): Promise<ChatMessage[]> {
  return api(
    `/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/messages`,
  )
}

export function postMessage(workspaceId: string, agentId: string, text: string): Promise<ChatMessage[]> {
  return api(
    `/v1/workspaces/${encodeURIComponent(workspaceId)}/agents/${encodeURIComponent(agentId)}/messages`,
    {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ text }),
    },
  )
}

export type WorkerCredentials = {
  id: string
  certificate_pem: string
  key_pem: string
}

export function createWorker(id: string): Promise<WorkerCredentials> {
  return api('/v1/admin/workers', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ id }),
  })
}
