import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { api, type Agent } from '../api'
import { useCatalog, isInactive } from '../layout/catalog'
import { agentStateKey, type AgentState } from '../layout/useAgentStates'
import styles from './Archive.module.css'

function post<T>(url: string, data: unknown) {
  return api<T>(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) })
}

const path = (a: Agent) => '/workspaces/' + encodeURIComponent(a.workspace_id) + '/agents/' + encodeURIComponent(a.agent_id)
const warning = 'Work will stop when the Worker confirms. Dispatched commands may keep running. Unarchiving will not resume work.'

export function ArchiveButton({ agent, state, icon, undo }: { agent: Agent; state?: AgentState; icon?: boolean; undo?: boolean }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(false)
  const archive = !isInactive(agent)
  if (agent.lifecycle === 'archiving' || agent.lifecycle === 'restoring') {
    return <span role="status">{agent.lifecycle === 'archiving' ? 'Archiving' : 'Restoring'} · Waiting for Worker</span>
  }
  const label = archive ? 'Archive' : undo ? 'Undo' : 'Unarchive'
  async function change() {
    if (archive && state !== 'idle' && state !== 'stopped' && !window.confirm('Archive ' + agent.name + '? ' + warning)) return
    setBusy(true)
    setError(false)
    try {
      const result = await post<Agent>('/v1' + path(agent) + (archive ? '/archive' : '/unarchive'), { lifecycle_version: agent.lifecycle_version ?? 0 })
      if (archive) window.dispatchEvent(new CustomEvent('agent-archived', { detail: result }))
    } catch { setError(true) }
    finally {
      window.dispatchEvent(new Event('catalog-changed'))
      setBusy(false)
    }
  }
  return <>
    <button className={icon ? styles.icon : styles.action} disabled={busy} onClick={() => void change()}
      aria-label={icon ? 'Archive ' + agent.name : label} title={archive ? 'Archive ' + agent.name : 'Restore without resuming'}>
      {icon ? <svg aria-hidden="true" width="15" height="15" viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.5">
        <path d="M2 3h16v4H2zM4 7v10h12V7M8 11h4" />
      </svg> : busy ? 'Saving…' : label}
    </button>
    {error && <small role="alert">Change unconfirmed. Refresh and retry.</small>}
  </>
}

const size = 20
type Page = { items: Agent[]; total: number }
type Result = { workspace_id: string; agent_id: string; error?: string }
export function Archive() {
  const { rows, agentStates, reload } = useCatalog()
  const [active, setActive] = useState(false)
  const [search, setSearch] = useState('')
  const [workspace, setWorkspace] = useState('')
  const [offset, setOffset] = useState(0)
  const [page, setPage] = useState<Page>()
  const [failed, setFailed] = useState(false)
  const [selection, setSelection] = useState<Record<string, Agent>>({})
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  const selected = Object.values(selection)
  const [revision, setRevision] = useState(0)
  const pending = page?.items.some(a => a.lifecycle === 'archiving' || a.lifecycle === 'restoring')
  useEffect(() => {
    if (active) return
    function refresh() { if (!document.hidden) setRevision(v => v + 1) }
    const timer = window.setInterval(refresh, pending ? 3000 : 30000)
    window.addEventListener('catalog-changed', refresh)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener('catalog-changed', refresh)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [active, pending])
  useEffect(() => {
    if (active) return
    const controller = new AbortController()
    const timer = window.setTimeout(() => {
      const params = new URLSearchParams({ q: search, workspace_id: workspace, offset: String(offset), limit: String(size) })
      void api<Page>('/v1/archived-agents?' + params, { signal: controller.signal }).then(result => {
        if (!controller.signal.aborted) { setPage(result); setFailed(false) }
      }).catch(() => { if (!controller.signal.aborted) setFailed(true) })
    }, 160)
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [active, search, workspace, offset, revision])
  const matches = active ? rows.flatMap(row => row.agents).filter(a => !isInactive(a) && (!workspace || a.workspace_id === workspace)
    && [a.workspace_id, a.agent_id, a.name].join(' ').toLowerCase().includes(search.trim().toLowerCase())) : []
  const items = active ? matches.slice(offset, offset + size) : page?.items
  const total = active ? matches.length : page?.total ?? 0
  function reset() { setRevision(v => v + 1); setOffset(0); setPage(undefined); setFailed(false) }
  async function submit() {
    if (!selected.length || !window.confirm('Archive ' + selected.length + ' selected agents? ' + warning)) return
    setBusy(true)
    setNotice('')
    try {
      const results = await post<Result[]>('/v1/agents/archive', { items: selected.map(a => ({
        workspace_id: a.workspace_id, agent_id: a.agent_id, lifecycle_version: a.lifecycle_version ?? 0,
      })) })
      const errors = results.filter(r => r.error)
      setNotice('Accepted ' + (results.length - errors.length) + ' of ' + selected.length + '. ' +
        errors.map(r => r.workspace_id + '/' + r.agent_id + ' (' + r.error + ')').join(', '))
      setSelection({})
      reset()
      if (!errors.length) setActive(false)
    } catch { setNotice('Archive unconfirmed. Check the list before retrying.') }
    finally { window.dispatchEvent(new Event('catalog-changed')); setBusy(false) }
  }
  return <section className={styles.archive}>
    <h1>Archived agents</h1>
    <div className={styles.controls}>
      {['Archived', 'Active'].map((label, i) => <button key={label} aria-pressed={active === !!i} disabled={busy}
        onClick={() => { setActive(!!i); reset(); setSelection({}); setNotice('') }}>{label}</button>)}
      {active && <button disabled={!selected.length || busy} onClick={() => void submit()}>Archive selected ({selected.length}/64)</button>}
    </div>
    <div className={styles.controls}>
      <input type="search" placeholder="Search name, ID or workspace" aria-label="Search agents" value={search}
        onChange={e => { setSearch(e.target.value); reset() }} />
      <select aria-label="Workspace" value={workspace} onChange={e => { setWorkspace(e.target.value); reset() }}>
        <option value="">All workspaces</option>
        {rows.map(({ workspace: w }) => <option key={w.id} value={w.id}>{w.id}</option>)}
      </select>
    </div>
    {notice && <p role="status">{notice}</p>}
    {failed && <p role="alert">Archive unavailable. <button onClick={() => { reset(); void reload() }}>Retry</button></p>}
    {!failed && !items && <p>Loading…</p>}
    {items?.length === 0 && <p>No matching agents.</p>}
    {items?.map(a => {
      const key = agentStateKey(a.workspace_id, a.agent_id)
      return <div className={styles.row} key={key}>
        {active && <input type="checkbox" aria-label={'Select ' + a.workspace_id + '/' + a.agent_id} checked={!!selection[key]}
          disabled={busy || (!selection[key] && selected.length >= 64)}
          onChange={() => { const next = { ...selection }; if (next[key]) delete next[key]; else next[key] = a; setSelection(next) }} />}
        <Link to={'/app' + path(a)}>{a.name}<small>{a.workspace_id} / {a.agent_id}</small></Link>
        {a.archived_at && <time dateTime={a.archived_at}>{new Date(a.archived_at).toLocaleString()}</time>}
        {active ? agentStates[key] : <ArchiveButton agent={a} />}
      </div>
    })}
    {(total > size || offset > 0) && <div className={styles.controls}>
      <button disabled={!offset} onClick={() => { setPage(undefined); setOffset(offset - size) }}>Previous</button>
      {total} agents · Page {1 + offset / size}
      <button disabled={offset + size >= total} onClick={() => { setPage(undefined); setOffset(offset + size) }}>Next</button>
    </div>}
  </section>
}
