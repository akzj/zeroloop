import { useEffect, useState } from 'react'
import { agentSnapshots, type AgentSnapshot } from '../api'
import type { WorkspaceRow } from './catalog'

const states = ['thinking', 'responding', 'executing', 'idle', 'stopped', 'compacting', 'recovering', 'failed', 'offline', 'unknown'] as const
export type AgentState = typeof states[number]
export type AgentStates = Record<string, AgentState>

export function hasLiveReply(state?: AgentState) {
  return state === 'thinking' || state === 'responding' || state === 'executing'
}

export function agentStateKey(workspace: string, agent: string) {
  return JSON.stringify([workspace, agent])
}

// Only an authenticated snapshot may establish a new Worker instance.
export function newer(current: AgentSnapshot | undefined, update: Partial<AgentSnapshot>, snapshot: boolean) {
  if (!current?.instance || current.instance !== update.instance) return snapshot
  // SSE only carries the state. A matching snapshot fills in the other fields.
  return (update.sequence ?? 0) > (current.sequence ?? 0) || (snapshot && update.sequence === current.sequence)
}

export function useAgentStates(rows: WorkspaceRow[], collapsed: Set<string>, active?: string) {
  const [snapshots, setSnapshots] = useState<Record<string, AgentSnapshot>>({})
  useEffect(() => subscribeAgentStates(rows.map(row => row.workspace.id), collapsed, active, setSnapshots),
    [rows, collapsed, active])
  const agentStates: AgentStates = Object.fromEntries(Object.entries(snapshots).map(([key, s]) => [key, s.state]))
  return { snapshots, agentStates }
}

type Snapshots = Record<string, AgentSnapshot>

export function subscribeAgentStates(workspaces: string[], collapsed: Set<string>, active: string | undefined,
  setSnapshots: (update: (previous: Snapshots) => Snapshots) => void) {
  const stream = new EventSource('/v1/agent-state')
  const requests = new Map<string, AbortController>()
  const timers = new Map<string, number>()
  const order = [...new Set([...(active ? [active] : []), ...workspaces.filter(w => !collapsed.has(w)), ...workspaces])]
  let generation = 0
  function invalidate(ws?: string) {
    setSnapshots(prev => Object.fromEntries(Object.entries(prev).map(([k, s]) =>
      [k, ws && s.workspace_id !== ws ? s : { ...s, state: 'unknown', can_resume: false, can_stop: false, can_compact: false }])))
  }
  async function sync(ws: string) {
    requests.get(ws)?.abort()
    const controller = new AbortController()
    requests.set(ws, controller)
    try {
      const result = await agentSnapshots(ws, controller.signal)
      if (controller.signal.aborted) return
      setSnapshots(prev => {
        const next = { ...prev }
        for (const item of result) {
          const key = agentStateKey(ws, item.agent_id)
          if (item.workspace_id === ws && states.includes(item.state) && newer(prev[key], item, true)) next[key] = item
        }
        return next
      })
    } catch {
      if (!controller.signal.aborted) invalidate(ws)
    } finally {
      if (requests.get(ws) === controller) requests.delete(ws)
    }
  }
  async function refresh() {
    const current = ++generation
    for (const ws of order) {
      if (current !== generation) return
      await sync(ws)
    }
  }
  function cancel() {
    generation++
    requests.forEach(c => c.abort())
    timers.forEach(t => window.clearTimeout(t))
    timers.clear()
  }
  function visible() { if (!document.hidden) void refresh() }
  function resync() { cancel(); void refresh() }
  function onControl(event: Event) {
    const item = (event as CustomEvent<AgentSnapshot>).detail
    if (item?.instance && order.includes(item.workspace_id)) {
      const key = agentStateKey(item.workspace_id, item.agent_id)
      setSnapshots(prev => newer(prev[key], item, false) ? { ...prev, [key]: item } : prev)
    }
    resync()
  }
  const catalog = () => window.dispatchEvent(new Event('catalog-changed'))
  let disconnected = false
  stream.onopen = () => {
    if (disconnected) catalog()
    disconnected = false
    resync()
  }
  stream.addEventListener('catalog', catalog)
  stream.addEventListener('resync', resync)
  stream.onmessage = event => {
    try {
      const update = JSON.parse(event.data)
      const ws = update.workspace_id
      if (!order.includes(ws) || !update.agent_id || !states.includes(update.state)) return
      const key = agentStateKey(ws, update.agent_id)
      if (['compacted', 'empty', 'failed'].includes(update.compact_result)) {
        window.dispatchEvent(new CustomEvent('agent-compact-result', { detail: { key, result: update.compact_result } }))
      }
      setSnapshots(prev => newer(prev[key], update, false)
        ? { ...prev, [key]: { ...prev[key], state: update.state, sequence: update.sequence,
          can_stop: update.state !== 'stopped', can_resume: ['stopped', 'recovering', 'failed'].includes(update.state),
          can_compact: false } } : prev)
      if (!timers.has(ws)) timers.set(ws, window.setTimeout(() => {
        timers.delete(ws)
        void sync(ws)
      }, 120))
    } catch { /* periodic reconciliation covers malformed or lost events */ }
  }
  stream.onerror = () => { disconnected = true; cancel(); invalidate() }
  document.addEventListener('visibilitychange', visible)
  window.addEventListener('agent-refresh', onControl)
  const timer = window.setInterval(visible, 30000)
  void refresh()
  return () => {
    cancel()
    stream.close()
    window.clearInterval(timer)
    window.removeEventListener('agent-refresh', onControl)
    document.removeEventListener('visibilitychange', visible)
  }
}
