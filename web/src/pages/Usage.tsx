import { useEffect, useState } from 'react'
import { api } from '../api'
import styles from './Usage.module.css'

type Totals = {
  calls: number; input_tokens: number; output_tokens: number; total_tokens: number
  cached_tokens: number; reasoning_tokens: number; retries: number; missing: number
  missing_cache: number; missing_reasoning: number; compaction_calls: number; failed: number
}
type Report = Totals & { today: Totals; lifetime: Totals } &
  Partial<Record<'days' | 'models' | 'agents' | 'purposes', Record<string, Totals>>>
export function usagePath(workspace?: string, agent?: string) {
  return '/v1' + (workspace ? '/workspaces/' + encodeURIComponent(workspace) : '') +
    (agent ? '/agents/' + encodeURIComponent(agent) : '')
}
export function day(offset = 0, now = Date.now()) {
  return new Date(now + 8 * 3600000 - offset * 86400000).toISOString().slice(0, 10)
}
export function cacheRate(t: Pick<Totals, 'input_tokens' | 'cached_tokens' | 'missing_cache'>) {
  return t.input_tokens && !t.missing_cache ? (100 * t.cached_tokens / t.input_tokens).toFixed(1) + '%' : '—'
}
export function Usage({ workspace, agent }: {workspace?: string; agent?: string}) {
  const [range, setRange] = useState(1)
  const [from, setFrom] = useState(day())
  const [to, setTo] = useState(day())
  const [data, setData] = useState<Report>()
  const [error, setError] = useState(false)
  const path = usagePath(workspace, agent)
  useEffect(() => {
    const c = new AbortController()
    setData(undefined)
    async function reload() {
      if (document.hidden) return
      const query = new URLSearchParams({from: range ? day(range - 1) : from, to: range ? day() : to})
      try {
        const result = await api<Report>(path + '/usage?' + query, {signal: c.signal})
        if (!c.signal.aborted) { setData(result); setError(false) }
      } catch { if (!c.signal.aborted) setError(true) }
    }
    void reload()
    const timer = setInterval(reload, 30000)
    document.addEventListener('visibilitychange', reload)
    return () => { c.abort(); clearInterval(timer); document.removeEventListener('visibilitychange', reload) }
  }, [path, range, from, to])
  return <section className={styles.panel} aria-label="Token usage">
    {workspace && <Budget key={path} path={path} agent={!!agent}/>}
    <strong>Token usage · UTC+8</strong>{' '}
    <select aria-label="Usage period" value={range} onChange={e => setRange(Number(e.target.value))}>
      <option value={1}>Today</option><option value={7}>7 days</option><option value={30}>30 days</option><option value={0}>Custom</option>
    </select>
    {!range && <><input type="date" aria-label="From" value={from} max={to} onChange={e => setFrom(e.target.value)}/>
      <input type="date" aria-label="Through" value={to} min={from} onChange={e => setTo(e.target.value)}/></>}
    {error ? <p role="alert">Usage unavailable</p> : !data ? <p>Loading…</p> : <>
      <p>Today {data.today.total_tokens.toLocaleString()} · Lifetime {data.lifetime.total_tokens.toLocaleString()}</p>
      <p>{data.calls} requests · {data.failed} unsuccessful or unknown · {data.retries} retries · {data.compaction_calls} compression requests</p>
      <p>Input {data.input_tokens.toLocaleString()} · Cached {data.cached_tokens.toLocaleString()} ({cacheRate(data)}) · Output {data.output_tokens.toLocaleString()} · Reasoning {data.reasoning_tokens.toLocaleString()}</p>
      <small>Missing reports · Usage {data.missing} · Cache {data.missing_cache} · Reasoning {data.missing_reasoning}</small>
      {(['days','agents','models','purposes'] as const).map(key => data[key] && <details key={key}>
        <summary>{key}</summary>
        {Object.entries(data[key]).map(([name,t]) => <div key={name}>{name} · {t.total_tokens.toLocaleString()} tokens · {t.calls} requests · {cacheRate(t)} cached</div>)}
      </details>)}
    </>}
  </section>
}

type Policy = Record<'daily_tokens'|'run_tokens'|'run_seconds'|'max_agents'|'max_jobs',number>
type BudgetView = { workspace: Policy; agent: Policy; workspace_today: Totals; active_jobs: number }
const labels = {
  daily_tokens: 'Daily tokens', run_tokens: 'Tokens per run', run_seconds: 'Seconds per run',
  max_agents: 'Concurrent Agents', max_jobs: 'Active jobs',
}
export function Budget({path, agent}: {path: string; agent: boolean}) {
  const [view,setView] = useState<BudgetView>()
  const [message,setMessage] = useState('')
  const [busy,setBusy] = useState(false)
  const scope = agent ? 'agent' : 'workspace'
  useEffect(() => {
    const c = new AbortController()
    api<BudgetView>(path + '/budget',{signal:c.signal}).then(v => {
      if (!c.signal.aborted) setView(v)
    }).catch(() => { if (!c.signal.aborted) setMessage('Budget unavailable') })
    return () => c.abort()
  },[path])
  async function save(policy: Policy) {
    setBusy(true)
    try {
      setView(await api<BudgetView>(path + '/budget',{method:'PUT', headers:{'Content-Type':'application/json'},body:JSON.stringify(policy)}))
      setMessage('Saved. Resume to recheck paused runs.')
    } catch { setMessage('Could not save budget') }
    finally { setBusy(false) }
  }
  const fields: (keyof Policy)[] = agent ? ['daily_tokens','run_tokens','run_seconds'] : ['daily_tokens','max_agents','max_jobs']
  return <details>
    <summary>{scope} budget {view && ('· daily limit ' + (view[scope].daily_tokens || 'unlimited'))}</summary>
    {view && <form onSubmit={e => {e.preventDefault();void save(view[scope])}}>
      <p>Workspace today {view.workspace_today.total_tokens} / {view.workspace.daily_tokens || '∞'} tokens · {view.active_jobs} active jobs</p>
      <p>0 means unlimited. Token and time limits apply before the next model request.</p>
      {fields.map(field => <label key={field}>{labels[field]}
        <input type="number" required min={0} max={field === 'run_seconds' ? 2**32 : 2**52} disabled={busy}
          value={Number.isNaN(view[scope][field]) ? '' : view[scope][field]}
          onChange={e => {setMessage('');setView({...view,[scope]:{...view[scope],[field]:e.target.valueAsNumber}})}}/>
      </label>)}
      <button disabled={busy}>Save budget</button>
    </form>}
    <span role="status">{message}</span>
  </details>
}
