import { useEffect, useId, useState, type ReactNode } from 'react'
import { Link, Outlet, useMatch } from 'react-router-dom'
import { listToolCalls, type ToolCall } from '../api'
import { loadCatalog, type Catalog, type WorkspaceRow } from './catalog'
import { AgentStateBadge } from './AgentStateBadge'
import { agentStateKey, useAgentStates, type AgentStates } from './useAgentStates'
import styles from './Workbench.module.css'
import { ToolIntentCard } from './ToolIntentCard'
import { ToolExecutionDetails } from './ToolExecutionDetails'
import { AgentContextLink } from './AgentContext'
import { useWorkspaceContext } from './useWorkspaceContext'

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
                  <WorkspaceAgents workspace={workspace.id} agents={agents} open={open} states={agentStates}
                    selectChat={() => setPane('chat')} />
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

function WorkspaceAgents({ workspace, agents, open, states, selectChat }: {
  workspace: string
  agents: WorkspaceRow['agents']
  open: boolean
  states: AgentStates
  selectChat: () => void
}) {
  const activity = agents.map(agent => states[agentStateKey(workspace, agent.agent_id)] || '').join(',')
  const usage = useWorkspaceContext(workspace, open && agents.length > 0, activity, activity.includes('running') || activity.includes('compacting'))
  if (!open) return null
  return (
    <ul className={styles.agents}>
      {agents.length === 0 && <li className={styles.noAgents}>No agents</li>}
      {agents.map(agent => {
        const state = states[agentStateKey(workspace, agent.agent_id)]
        return (
          <AgentContextLink key={agent.agent_id} to={agentPath(workspace, agent.agent_id)}
            title={agent.agent_id} selectChat={selectChat} usage={usage.get(agent.agent_id)}
            className={active => `${styles.agent} ${active ? styles.selected : ''}`}>
            <span aria-hidden="true" className={styles.agentIcon} />
            <span className={styles.ellipsis}>{agent.name}</span>
            {state ? <AgentStateBadge state={state} /> :
              agent.name !== agent.agent_id && <span className={styles.agentId}>{agent.agent_id}</span>}
          </AgentContextLink>
        )
      })}
    </ul>
  )
}

function ToolHistory({ workspace, agent }: { workspace: string; agent: string }) {
  const [calls, setCalls] = useState<ToolCall[]>([])
  const [preview, setPreview] = useState<{ id: string; anchor: HTMLElement } | null>(null)
  const previewId = useId()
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

  useEffect(() => {
    if (!preview) return
    const dismiss = () => setPreview(null)
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') dismiss()
    }
    window.addEventListener('keydown', onKey)
    window.addEventListener('resize', dismiss)
    window.addEventListener('scroll', dismiss, true)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', dismiss)
      window.removeEventListener('scroll', dismiss, true)
    }
  }, [preview])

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
          const showing = preview?.id === call.id
          const hide = () => setPreview(current => current?.id === call.id ? null : current)
          return (
            <li key={call.id} onPointerLeave={() => {
              if (!preview?.anchor.matches(':focus-visible')) hide()
            }}>
              <ToolCallDisclosure call={call} workspace={workspace} agent={agent}>
                <summary
                  aria-describedby={showing ? previewId : undefined}
                  onPointerEnter={event => {
                    if (event.pointerType !== 'touch') setPreview({ id: call.id, anchor: event.currentTarget })
                  }}
                  onFocus={event => {
                    if (event.currentTarget.matches(':focus-visible')) setPreview({ id: call.id, anchor: event.currentTarget })
                  }}
                  onBlur={hide}
                  onClick={hide}
                >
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
              </ToolCallDisclosure>
              {showing && <ToolIntentCard id={previewId} anchor={preview.anchor} intent={call.intent} />}
            </li>
          )
        })}
      </ol>
    </div>
  )
}

function ToolCallDisclosure({ call, workspace, agent, children }: {
  call: ToolCall
  workspace: string
  agent: string
  children: ReactNode
}) {
  const [open, setOpen] = useState(false)
  return (
    <details className={styles.call} onToggle={event => {
      if (event.target === event.currentTarget) setOpen(event.currentTarget.open)
    }}>
      {children}
      {open && <ToolExecutionDetails call={call} workspace={workspace} agent={agent} />}
    </details>
  )
}

function formatTime(date: string) {
  return new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(new Date(date))
}
