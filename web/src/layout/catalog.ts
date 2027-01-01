import { createContext } from 'react'
import { useOutletContext } from 'react-router-dom'
import { listAgents, listWorkspaces, type Agent, type Workspace } from '../api'
import type { AgentEvents } from './useAgentEvents'
import type { AgentStates } from './useAgentStates'

export const JobReadOnly = createContext(false)

export function isInactive(a?: Agent) {
  return !!a?.lifecycle && a.lifecycle !== 'active'
}

export type WorkspaceRow = { workspace: Workspace; agents: Agent[] }
export type Catalog = { agentCreated: (workspace: string, created: Agent) => void; rows: WorkspaceRow[]; reload: () => Promise<void>; error: string | null; agentStates: AgentStates; snapshots: Record<string, import('../api').AgentSnapshot>; events: AgentEvents }

export function useCatalog() {
  return useOutletContext<Catalog>()
}

export async function loadCatalog(signal?: AbortSignal, current?: string, undo?: string): Promise<WorkspaceRow[]> {
  const workspaces = await listWorkspaces(signal)
  return Promise.all(workspaces.map(async workspace => ({ workspace, agents: await listAgents(workspace.id, signal, workspace.id === current || workspace.id === undo) })))
}
