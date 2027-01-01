import { useEffect, useState } from 'react'
import { listWorkspaceContext, type AgentContext } from '../api'

export function useWorkspaceContext(workspace: string, open: boolean, activity: string, active: boolean, agent?: string) {
  const [usage, setUsage] = useState(() => new Map<string, AgentContext>())
  useEffect(() => {
    if (!open) return
    const controller = new AbortController()
    let pending = false
    async function refresh() {
      if (pending) return
      pending = true
      try {
        const samples = await listWorkspaceContext(workspace, controller.signal, agent)
        if (!controller.signal.aborted) {
          setUsage(new Map(samples.map(sample => [sample.agent_id, sample])))
        }
      } catch {
        // Keep the last successfully read sample through a temporary connection failure.
      } finally {
        pending = false
      }
    }
    void refresh()
    const timer = active ? window.setInterval(() => void refresh(), 5000) : undefined
    return () => {
      controller.abort()
      window.clearInterval(timer)
    }
  }, [workspace, open, activity, active, agent])
  return usage
}
