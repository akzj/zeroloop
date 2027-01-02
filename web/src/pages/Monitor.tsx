import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { agentControl, listMessages, type Agent, type AgentSnapshot, type ChatMessage } from '../api'
import { isInactive, useCatalog } from '../layout/catalog'
import { AgentStateBadge } from '../layout/AgentStateBadge'
import { agentStateKey, hasLiveReply } from '../layout/useAgentStates'
import { SkillDetails } from './SkillDetails'
import dashboard from './UsageDashboard.module.css'
import css from './Monitor.module.css'

function category(state: AgentSnapshot['state']) {
  if (hasLiveReply(state) || state === 'compacting') return 'Running'
  if (state === 'idle') return 'Idle'
  if (state === 'stopped') return 'Stopped'
  return 'Needs attention'
}

export function Monitor() {
  const { rows, snapshots, error } = useCatalog()
  const [filter, setFilter] = useState('All')
  const [query, setQuery] = useState('')
  const agents = rows.flatMap(({ workspace, agents }) => {
    const names = new Map(agents.map(a => [a.agent_id, a.name]))
    return agents.filter(a => !isInactive(a)).map(agent => {
      const key = agentStateKey(workspace.id, agent.agent_id)
      const snapshot = snapshots[key]
      const parent = agent.parent_agent_id && (names.get(agent.parent_agent_id) ?? agent.parent_agent_id)
      return { key, agent, parent, snapshot, group: category(snapshot?.state ?? 'unknown') }
    })
  })
  const visible = agents.filter(({ agent: a, group, parent }) =>
    (filter === 'All' || group === filter) && [a.workspace_id, a.name, a.agent_id, a.model, parent]
      .some(value => value?.toLowerCase().includes(query.trim().toLowerCase())))
  return <section className={dashboard.dashboard} aria-label="Agent monitor">
    <div className={dashboard.controls}>
      <input type="search" aria-label="Filter agents" placeholder="Workspace, agent or model" value={query} onChange={e => setQuery(e.target.value)} />
      <small>Live states · Rechecked every 30s</small>
    </div>
    <div className={css.filters} aria-label="Filter by state" role="group">
      {['All', 'Needs attention', 'Running', 'Stopped', 'Idle'].map(f =>
        <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>{f} <b>{f === 'All' ? agents.length : agents.filter(a => a.group === f).length}</b></button>)}
    </div>
    {error && <p role="alert">{error}</p>}
    {!visible.length && <p>{agents.length ? 'No matching agents.' : 'No active agents in the catalog.'}</p>}
    {visible.map(item => <AgentRow key={item.key} agent={item.agent} parent={item.parent} snapshot={item.snapshot} />)}
  </section>
}

function AgentRow({ agent, parent, snapshot }: { agent: Agent; parent?: string; snapshot?: AgentSnapshot }) {
  const { workspace_id: ws, agent_id: id } = agent
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  const [open, setOpen] = useState(false)
  const state = snapshot?.state ?? 'unknown'
  const path = '/app/workspaces/' + encodeURIComponent(ws) + '/agents/' + encodeURIComponent(id)
  async function control(action: 'stop' | 'resume') {
    if (busy) return
    setBusy(true)
    setNotice('')
    let result: AgentSnapshot | undefined
    try {
      result = await agentControl(ws, id, action, AbortSignal.timeout(15000))
      if (['offline', 'unknown'].includes(result.state)) setNotice('Unable to confirm the operation.')
    } catch {
      setNotice('Operation unconfirmed. Refreshing state…')
    } finally {
      window.dispatchEvent(new CustomEvent('agent-refresh', { detail: result }))
      setBusy(false)
    }
  }
  return <article className={dashboard.panel}>
    <div className={css.row}>
      <div className={css.identity}>
        <small>{ws} / {parent ? parent + ' / Sub-agent' : agent.child_profile_id ? 'Parent' : 'Agent'}</small>
        <Link to={path}>{agent.name}</Link>
        <small>{agent.model ?? agent.llm_profile_id}</small>
      </div>
      <AgentStateBadge state={state} />
      <div className={css.actions}>
        {snapshot?.can_stop && <button disabled={busy} onClick={() => void control('stop')}>Stop</button>}
        {snapshot?.can_resume && <button disabled={busy} onClick={() => void control('resume')}>{state === 'recovering' ? 'Retry now' : 'Resume'}</button>}
        <Link to={path}>Open chat →</Link>
      </div>
    </div>
    {snapshot && state !== 'unknown' && state !== 'offline' && <div className={css.meta}>
      {snapshot.pending} pending · {snapshot.deliveries} unconfirmed
      {!!snapshot.total_tokens && <> · {snapshot.total_tokens.toLocaleString()} context tokens</>}
      {snapshot.failure_code && <span className={css.warning}> · {snapshot.failure_code}</span>}
      {state === 'recovering' && snapshot.retry_at && <> · Retry {new Date(snapshot.retry_at).toLocaleString()}</>}
    </div>}
    {notice && <div role="alert">{notice}</div>}
    {state === 'stopped' && <small>Dispatched commands may still be running.</small>}
    <SkillDetails agent={agent} snapshot={snapshot} />
    {(parent || agent.child_profile_id) && <details className={css.activity} onToggle={e => setOpen(e.currentTarget.open)}>
      <summary>Recent incoming team messages</summary>
      {open && <TeamMessages ws={ws} id={id} />}
    </details>}
  </article>
}

function TeamMessages({ ws, id }: { ws: string; id: string }) {
  const [messages, setMessages] = useState<ChatMessage[]>()
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    let pending = false
    async function refresh() {
      if (pending || document.hidden) return
      pending = true
      try {
        const page = await listMessages(ws, id, 'latest', signal)
        if (!signal.aborted) {
          setMessages(page.messages.filter(m => m.from_agent).slice(-5).reverse())
          setFailed(false)
        }
      } catch {
        if (!signal.aborted) setFailed(true)
      } finally { pending = false }
    }
    void refresh()
    const timer = window.setInterval(refresh, 15000)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      controller.abort()
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [ws, id])
  if (failed) return <p role="alert">Team messages unavailable.</p>
  if (!messages) return <p>Loading…</p>
  if (!messages.length) return <p>No team messages in the latest chat page.</p>
  return <ol>{messages.map(m => <li key={m.id}>
    <small>{m.from_agent} · {m.id.startsWith('update:') ? 'Update' : m.id.startsWith('report:') ? 'Report' : 'Task'} · {new Date(m.at).toLocaleString()}</small>
    <p>{m.text}</p>
  </li>)}</ol>
}
