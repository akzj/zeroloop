import { ArchiveButton } from '../pages/Archive'
import { Fragment, useCallback, useEffect, useId, useRef, useState } from 'react'
import { Link, Outlet, useMatch, useNavigate } from 'react-router-dom'
import { type Agent, type AgentSnapshot, type ToolCall } from '../api'
import { toolCallProgress } from './toolCallProgress'
import { JobReadOnly, isInactive, loadCatalog, type Catalog, type WorkspaceRow } from './catalog'
import { AgentStateBadge } from './AgentStateBadge'
import { agentStateKey, hasLiveReply, useAgentStates, type AgentStates } from './useAgentStates'
import styles from './Workbench.module.css'
import { CreateAgentDialog } from './CreateAgentDialog'
import { ToolPreviewCard } from './ToolPreviewCard'
import { AgentMenu } from './AgentMenu'
import { AgentTreeItem } from './AgentTreeItem'
import { AgentContextLink } from './AgentContext'
import { useAgentEvents } from './useAgentEvents'
import { useWorkspaceContext } from './useWorkspaceContext'

type Pane = 'explorer' | 'chat' | 'tools'

function agentPath(workspace: string, agent: string) {
  return `/app/workspaces/${encodeURIComponent(workspace)}/agents/${encodeURIComponent(agent)}`
}

export function Workbench() {
  const navigate = useNavigate()
  const [createIn, setCreateIn] = useState<string | null>(null)
  const active = useMatch('/app/workspaces/:ws/agents/:agent')
  const ws = active?.params.ws
  const agent = active?.params.agent
  const [rows, setRows] = useState<WorkspaceRow[]>([])
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set())
  const [pane, setPane] = useState<Pane>('chat')
  const {agentStates, snapshots} = useAgentStates(rows, collapsed, ws)
  const events = useAgentEvents(ws, agent)

  const selected = rows.find(row => row.workspace.id === ws)?.agents.find(a => a.agent_id === agent)
  const pending = rows.some(row => row.agents.some(a => a.lifecycle === 'archiving' || a.lifecycle === 'restoring'))
  const [undo, setUndo] = useState<Agent>()
  const request = useRef<AbortController | null>(null)
  const reload = useCallback(async () => {
    request.current?.abort()
    const controller = new AbortController()
    request.current = controller
    try {
      const next = await loadCatalog(controller.signal, ws, undo?.workspace_id)
      if (controller.signal.aborted) return
      setRows(prev => JSON.stringify(prev) === JSON.stringify(next) ? prev : next)
      setError(null)
    } catch (err) {
      if (!controller.signal.aborted) setError(err instanceof Error ? err.message : 'Could not load workspaces.')
    } finally {
      if (!controller.signal.aborted) setLoading(false)
    }
  }, [ws, undo])

  useEffect(() => {
    let timer = window.setTimeout(() => void reload(), 0)
    function refresh() {
      window.clearTimeout(timer)
      timer = window.setTimeout(() => void reload(), 100)
    }
    function archived(event: Event) { setUndo((event as CustomEvent<Agent>).detail) }
    window.addEventListener('catalog-changed', refresh)
    window.addEventListener('agent-archived', archived)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      request.current?.abort()
      window.clearTimeout(timer)
      window.removeEventListener('catalog-changed', refresh)
      window.removeEventListener('agent-archived', archived)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [reload])
  useEffect(() => {
    const timer = window.setInterval(() => {
      if (!document.hidden) void reload()
    }, pending ? 3000 : 30000)
    return () => window.clearInterval(timer)
  }, [pending, reload])
  useEffect(() => {
    if (!undo) return
    const timer = window.setTimeout(() => setUndo(undefined), 12000)
    return () => window.clearTimeout(timer)
  }, [undo])
  const archived = undo && rows.find(row => row.workspace.id === undo.workspace_id)?.agents
    .find(a => a.agent_id === undo.agent_id && a.lifecycle_version === undo.lifecycle_version)

  function toggleWorkspace(id: string) {
    setCollapsed(current => {
      const next = new Set(current)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  function agentCreated(workspace: string, created: Agent) {
    setRows(current => current.map(row => row.workspace.id === workspace ? {
      ...row, agents: [...row.agents.filter(agent => agent.agent_id !== created.agent_id), created],
    } : row))
    setCollapsed(current => {
      const next = new Set(current)
      next.delete(workspace)
      return next
    })
    setCreateIn(null)
    setPane('chat')
    void navigate(agentPath(workspace, created.agent_id))
  }

  return (
    <JobReadOnly.Provider value={!selected || isInactive(selected)}>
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
        <Link className={styles.archiveLink} to="/app/workspaces/archive" onClick={() => setPane('chat')}>Archived agents</Link>
        <div className={styles.scroll}>
          {loading && <p className={styles.empty}>Loading workspaces…</p>}
          {error && <p className={styles.error} role="alert">{error}</p>}
          {!loading && !error && rows.length === 0 && <p className={styles.empty}>No workspaces yet.</p>}
          <nav className={styles.tree} aria-label="Agents">
            {rows.map(({ workspace, agents }) => {
              const open = !collapsed.has(workspace.id)
              return (
                <div key={workspace.id} className={styles.group}>
                  <div className={styles.workspaceRow}>
                    <button type="button" className={styles.workspace} aria-expanded={open} onClick={() => toggleWorkspace(workspace.id)}>
                      <span aria-hidden="true" className={open ? styles.chevronOpen : styles.chevron} />
                      <span aria-hidden="true" className={styles.folder} />
                      <span className={styles.ellipsis} title={workspace.id}>{workspace.id}</span>
                    </button>
                    <button type="button" className={styles.addAgent} aria-label={`Create agent in ${workspace.id}`}
                      aria-haspopup="dialog" title="Create agent" onClick={() => setCreateIn(workspace.id)}>+</button>
                  </div>
                  <WorkspaceAgents workspace={workspace.id} agents={agents.filter(a => !isInactive(a))} open={open} states={agentStates} snapshots={snapshots}
                    selectChat={() => setPane('chat')} />
                </div>
              )
            })}
          </nav>
        </div>
      </aside>

      <div className={styles.center}>
        {active && !selected ? <p className={styles.empty}>{loading ? 'Loading conversation…' : error ?? 'Agent unavailable.'}</p> :
          <Outlet context={{ agentCreated, rows, error, reload, agentStates, snapshots, events } satisfies Catalog} />}
      </div>

      <aside className={styles.tools} aria-label="Tool calls">
        <div className={styles.panelHeader}>
          <h2>Tool calls</h2>
        </div>
        {ws && agent ? <ToolHistory key={JSON.stringify([ws, agent])} workspace={ws} agent={agent} calls={events.calls} loading={events.loading} error={events.error} /> :
          <p className={styles.empty}>Open an Agent to see its tool calls.</p>}
      </aside>
      {createIn !== null && <CreateAgentDialog key={createIn} workspace={createIn}
        onDismiss={() => setCreateIn(null)} onCreated={created => agentCreated(createIn, created)} />}
      {archived?.lifecycle === 'archived' && <div role="status" className={styles.undo}>
        Archived {archived.name} <ArchiveButton agent={archived} undo />
      </div>}
    </section>
    </JobReadOnly.Provider>
  )
}

function WorkspaceAgents({ workspace, agents, open, states, snapshots, selectChat }: {
  workspace: string
  agents: WorkspaceRow['agents']
  open: boolean
  states: AgentStates
  snapshots: Record<string, AgentSnapshot>
  selectChat: () => void
}) {
  const activity = agents.map(agent => {
    const state = states[agentStateKey(workspace, agent.agent_id)]
    return hasLiveReply(state) ? 'active' : state
  })
  const usage = useWorkspaceContext(workspace, open && agents.length > 0, activity.join(','), activity.includes('active') || activity.includes('compacting'))
  if (!open) return null
  const ids = new Set(agents.map(a => a.agent_id))
  const groups = new Map<string, Agent[]>()
  const roots = agents.filter(a => {
    if (!a.parent_agent_id || !ids.has(a.parent_agent_id)) return true
    const children = groups.get(a.parent_agent_id) ?? []
    children.push(a)
    groups.set(a.parent_agent_id, children)
    return false
  })
  function renderAgent(agent: Agent) {
    const state = states[agentStateKey(workspace, agent.agent_id)]
    return (
      <AgentTreeItem key={agent.agent_id} workspace={workspace} agent={agent.agent_id}>
        <AgentMenu agent={agent} snapshot={snapshots[agentStateKey(workspace, agent.agent_id)]}>
          <AgentContextLink to={agentPath(workspace, agent.agent_id)}
            title={agent.parent_agent_id ? "Sub-agent of " + agent.parent_agent_id : agent.agent_id} selectChat={selectChat} usage={usage.get(agent.agent_id)}
            className={active => `${styles.agent} ${active ? styles.selected : ''}`}>
            <span aria-hidden="true" className={styles.agentIcon} />
            <span className={styles.ellipsis}>{agent.name}</span>
            {agent.child_profile_id && <small className={styles.teamBadge} title={"Sub-agent profile: " + agent.child_profile_id}>Team</small>}
            {state ? <AgentStateBadge state={state} /> :
              agent.name !== agent.agent_id && <span className={styles.agentId}>{agent.agent_id}</span>}
          </AgentContextLink>
        </AgentMenu>
      </AgentTreeItem>
    )
  }
  return (
    <ul className={styles.agents}>
      {agents.length === 0 && <li className={styles.noAgents}>No agents</li>}
      {roots.map(agent => {
        const children = groups.get(agent.agent_id)
        if (!children) return renderAgent(agent)
        return <Fragment key={agent.agent_id}>
          {renderAgent(agent)}
          <li><details className={styles.children} open>
            <summary>Sub-agents · {children.length}</summary>
            <ul className={styles.agents}>{children.map(renderAgent)}</ul>
          </details></li>
        </Fragment>
      })}
    </ul>
  )
}

function ToolStatusIcon({ state, active, failed }: ReturnType<typeof toolCallProgress>) {
  return (
    <svg className={styles.callIcon} data-status={active ? 'active' : failed ? 'failed' : 'inactive'}
      aria-hidden="true" width="14" height="14" viewBox="0 0 16 16" fill="none"
      stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
      {active ? (
        <>
          <circle cx="8" cy="8" r="6.5" opacity="0.2" />
          <path d="M1.5 8A6.5 6.5 0 0 1 8 1.5" opacity="0.55" />
          <path d="M8 1.5A6.5 6.5 0 0 1 14.5 8" />
        </>
      ) : failed ? (
        <path d="M3.5 3.5l9 9m0-9-9 9" />
      ) : state === 'Cancelled' ? (
        <rect x="3.5" y="3.5" width="9" height="9" rx="2" />
      ) : (
        <path d="M2 8.25 6.25 12.5 14 4" />
      )}
    </svg>
  )
}

function ToolHistory({ workspace, agent, calls, loading, error }: {
  workspace: string; agent: string; calls: ToolCall[]; loading: boolean; error: string | null
}) {
  const [preview, setPreview] = useState<{ id: string; anchor: HTMLElement } | null>(null)
  const previewId = useId()
  const cardRef = useRef<HTMLDivElement>(null)
  const closeTimer = useRef<number | undefined>(undefined)

  function cancelClose() {
    window.clearTimeout(closeTimer.current)
  }

  function interactingWithCard() {
    const card = cardRef.current
    const selection = window.getSelection()
    return card?.contains(document.activeElement) ||
      (selection && !selection.isCollapsed && card?.contains(selection.anchorNode))
  }

  function show(call: ToolCall, anchor: HTMLElement) {
    if (interactingWithCard()) return
    cancelClose()
    setPreview(current => current?.id === call.id ? current : { id: call.id, anchor })
  }

  function scheduleClose() {
    cancelClose()
    closeTimer.current = window.setTimeout(() => {
      setPreview(current => {
        const card = cardRef.current
        if (card?.matches(':hover') || interactingWithCard() ||
            current?.anchor.matches(':hover, :focus-visible')) return current
        return null
      })
    }, 350)
  }
  useEffect(() => () => window.clearTimeout(closeTimer.current), [])

  useEffect(() => {
    if (!preview) return
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setPreview(null)
    }
    const onPointer = (event: PointerEvent) => {
      if (event.target instanceof Node && !preview.anchor.contains(event.target) && !cardRef.current?.contains(event.target)) {
        setPreview(null)
      }
    }
    window.addEventListener('keydown', onKey)
    window.addEventListener('pointerdown', onPointer)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('pointerdown', onPointer)
    }
  }, [preview])

  return (
    <div className={styles.scroll}>
      {loading && <p className={styles.empty}>Loading tool calls…</p>}
      {error && <p className={styles.error} role="alert">{error}</p>}
      {!loading && !error && calls.length === 0 && <p className={styles.empty}>No tool calls yet.</p>}
      <ol className={styles.callList}>
        {calls.map(call => {
          const progress = toolCallProgress(call)
          const { state } = progress
          const showing = preview?.id === call.id
          return (
            <li key={call.id}>
              <button type="button" className={styles.call}
                aria-label={[call.intent, call.name, state, formatTime(call.at)].filter(Boolean).join(', ')}
                aria-controls={showing ? previewId : undefined} aria-expanded={showing}
                onPointerEnter={event => {
                  if (event.pointerType !== 'touch') show(call, event.currentTarget)
                }}
                onPointerLeave={scheduleClose}
                onFocus={event => {
                  if (event.currentTarget.matches(':focus-visible')) show(call, event.currentTarget)
                }}
                onBlur={scheduleClose}
                onClick={event => show(call, event.currentTarget)}
              >
                <ToolStatusIcon {...progress} />
                <span className={styles.callIntent}>{call.intent || call.name}</span>
                <time dateTime={call.at} title={new Date(call.at).toLocaleString()}>{formatTime(call.at)}</time>
              </button>
              {showing && <ToolPreviewCard id={previewId} anchor={preview.anchor} cardRef={cardRef}
                call={call} workspace={workspace} agent={agent} state={state}
                onEnter={cancelClose} onLeave={scheduleClose} onClose={() => setPreview(null)}
              />}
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
