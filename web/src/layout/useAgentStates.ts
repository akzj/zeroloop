import { useEffect, useState } from 'react'

const states = ['running', 'waiting', 'stopped', 'compacting'] as const
export type AgentState = typeof states[number]
export type AgentStates = Record<string, AgentState>

export function agentStateKey(workspace: string, agent: string) {
  return JSON.stringify([workspace, agent])
}

export function useAgentStates() {
  const [observed, setObserved] = useState<AgentStates>({})
  useEffect(() => {
    const stream = new EventSource('/v1/agent-state')
    stream.onmessage = event => {
      try {
        const update = JSON.parse(event.data)
        if (!update || typeof update.workspace_id !== 'string' || typeof update.agent_id !== 'string' ||
            !states.includes(update.state)) return
        const key = agentStateKey(update.workspace_id, update.agent_id)
        const state: AgentState = update.state
        if (['compacted', 'empty', 'failed'].includes(update.compact_result)) {
          window.dispatchEvent(new CustomEvent('agent-compact-result', { detail: { key, result: update.compact_result } }))
        }
        setObserved(previous => previous[key] === state ? previous : { ...previous, [key]: state })
      } catch {
        // The next observation can still update the display.
      }
    }
    stream.onerror = () => setObserved({})
    return () => stream.close()
  }, [])
  return observed
}
