import { useEffect, useState } from 'react'
import { Link, NavLink, Outlet, useMatch } from 'react-router-dom'
import { listToolCalls, type ToolCall } from '../api'
import { loadCatalog, type Catalog, type WorkspaceRow } from './catalog'
import { AgentStateBadge } from './AgentStateBadge'
import { agentStateKey, useAgentStates } from './useAgentStates'
import styles from './Workbench.module.css'

type Pane = 'explorer' | 'chat' | 'tools'

function agentPath(workspace: string, agent: string) {
  return `/app/workspaces/${encodeURIComponent(workspace)}/agents/${encodeURIComponent(agent)}`
}

export function Workbench() {
  const active = useMatch('/app/workspaces/:ws/agents/:agent')
  const ws = active?.params.ws
  const agent = active?.params.agent
  const [rows, setRows] = useState<WorkspaceRow[]>([])
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set())
  const [pane, setPane] = useState<Pane>('chat')
  const agentStates = useAgentStates()

  async function reload() {
    setRows(await loadCatalog())
    setError(null)
  }

  useEffect(() => {
    const controller = new AbortController()
    void loadCatalog(controller.signal)
      .then(next => { if (!controller.signal.aborted) setRows(next) })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) setError(err instanceof Error ? err.message : 'Could not load workspaces.')
      })
      .finally(() => { if (!controller.signal.aborted) setLoading(false) })
    return () => controller.abort()
  }, [])

  function toggleWorkspace(id: string) {
    setCollapsed(current => {
      const next = new Set(current)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  return (
    <section className={styles.workbench} data-pane={pane} aria-label="Agent workbench">
      <nav className={styles.panes} aria-label="Workbench panels">
        {(['explorer', 'chat', 'tools'] as const).map(item => (
          <button key={item} type="button" aria-pressed={pane === item} onClick={() => setPane(item)}>
            {{ explorer: 'Workspaces', chat: 'Chat', tools: 'Tool calls' }[item]}
          </button>
        ))}
      </nav>

      <aside className={styles.explorer} aria-label="Workspaces and agents">
        <div className={styles.panelHeader}>
          <h2>Workspaces</h2>
          <Link to="/app/workspaces" className={styles.manage} onClick={() => setPane('chat')} title="Manage workspaces">
            <span aria-hidden="true">+</span> Manage
          </Link>
        </div>
        <div className={styles.scroll}>
          {loading && <p className={styles.empty}>Loading workspaces…</p>}
          {error && <p className={styles.error} role="alert">{error}</p>}
          {!loading && !error && rows.length === 0 && <p className={styles.empty}>No workspaces yet.</p>}
          <nav className={styles.tree} aria-label="Agents">
            {rows.map(({ workspace, agents }) => {
              const open = !collapsed.has(workspace.id)
              return (
                <div key={workspace.id} className={styles.group}>
                  <button type="button" className={styles.workspace} aria-expanded={open} onClick={() => toggleWorkspace(workspace.id)}>
                    <span aria-hidden="true" className={open ? styles.chevronOpen : styles.chevron} />
                    <span aria-hidden="true" className={styles.folder} />
                    <span className={styles.ellipsis} title={workspace.id}>{workspace.id}</span>
                  </button>
                  {open && (
                    <ul className={styles.agents}>
                      {agents.length === 0 && <li className={styles.noAgents}>No agents</li>}
                      {agents.map(item => {
                        const state = agentStates[agentStateKey(workspace.id, item.agent_id)]
                        return (
                          <li key={item.agent_id}>
                            <NavLink
                              end
                              to={agentPath(workspace.id, item.agent_id)}
                              onClick={() => setPane('chat')}
                              className={({ isActive }) => `${styles.agent} ${isActive ? styles.selected : ''}`}
                              title={item.agent_id}
                            >
                              <span aria-hidden="true" className={styles.agentIcon} />
                              <span className={styles.ellipsis}>{item.name}</span>
                              {state ? <AgentStateBadge state={state} /> :
                                item.name !== item.agent_id && <span className={styles.agentId}>{item.agent_id}</span>}
                            </NavLink>
                          </li>
                        )
                      })}
                    </ul>
                  )}
                </div>
              )
            })}
          </nav>
        </div>
      </aside>

      <div className={styles.center}>
        <Outlet context={{ rows, error, reload, agentStates } satisfies Catalog} />
      </div>

      <aside className={styles.tools} aria-label="Tool calls">
        <div className={styles.panelHeader}>
          <h2>Tool calls</h2>
        </div>
        {ws && agent ? <ToolHistory key={JSON.stringify([ws, agent])} workspace={ws} agent={agent} /> :
          <p className={styles.empty}>Open an Agent to see its tool calls.</p>}
      </aside>
    </section>
  )
}

function ToolHistory({ workspace, agent }: { workspace: string; agent: string }) {
  const [calls, setCalls] = useState<ToolCall[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    let pending = false
    async function refresh() {
      if (pending) return
      pending = true
      try {
        const calls = await listToolCalls(workspace, agent, controller.signal)
        if (!controller.signal.aborted) {
          setCalls(calls)
          setError(null)
        }
      } catch (err: unknown) {
        if (!controller.signal.aborted) setError(err instanceof Error ? err.message : 'Could not load tool history.')
      } finally {
        if (!controller.signal.aborted) setLoading(false)
        pending = false
      }
    }
    void refresh()
    const timer = window.setInterval(() => void refresh(), 2000)
    return () => {
      controller.abort()
      window.clearInterval(timer)
    }
  }, [workspace, agent])

  return (
    <div className={styles.scroll}>
      {loading && <p className={styles.empty}>Loading tool calls…</p>}
      {error && <p className={styles.error} role="alert">{error}</p>}
      {!loading && !error && calls.length === 0 && <p className={styles.empty}>No tool calls yet.</p>}
      <ol className={styles.callList}>
        {calls.map(call => {
          const failed = call.state === 'failed' || call.job_state === 'result_unknown' || (call.job_exit_code ?? 0) !== 0
          const jobStates: Record<string, string> = { accepted: 'Running', claimed: 'Pending', finished: 'Completed', result_unknown: 'Outcome unknown' }
          const state = call.job_state === 'result_unknown' ? jobStates.result_unknown : failed ? 'Failed' :
            (jobStates[call.job_state ?? ''] ?? call.job_state ?? call.state)
          const active = !failed && (call.state === 'running' || ['pending', 'claimed', 'accepted'].includes(call.job_state ?? ''))
          return (
            <li key={call.id}>
              <details className={styles.call}>
                <summary>
                  <span className={`${styles.callIcon} ${failed ? styles.failed : active ? styles.running : ''}`} aria-hidden="true">›_</span>
                  <span className={styles.callTitle}>
                    {call.intent && <span className={styles.callIntent}>{call.intent}</span>}
                    <code title={call.name}>{call.name}</code>
                    <span className={failed ? styles.failed : active ? styles.running : styles.callState}>{state}</span>
                  </span>
                  <time dateTime={call.at} title={new Date(call.at).toLocaleString()}>{formatTime(call.at)}</time>
                </summary>
                <dl className={styles.callDetails}>
                  {call.intent && <><dt>Intent</dt><dd>{call.intent}</dd></>}
                  <dt>Started</dt><dd>{new Date(call.at).toLocaleString()}</dd>
                  {call.finished_at && <><dt>Finished</dt><dd>{new Date(call.finished_at).toLocaleString()}</dd></>}
                  {call.executor_id && <><dt>Executor</dt><dd><code>{call.executor_id}</code></dd></>}
                  {call.recipient && <><dt>Recipient</dt><dd><code>{call.recipient}</code></dd></>}
                  {call.job_id && <><dt>Job</dt><dd><code>{call.job_id}</code></dd></>}
                  {call.job_exit_code !== undefined && <><dt>Exit code</dt><dd><code>{call.job_exit_code}</code></dd></>}
                </dl>
              </details>
            </li>
          )
        })}
      </ol>
    </div>
  )
}

function formatTime(date: string) {
  return new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(new Date(date))
}
