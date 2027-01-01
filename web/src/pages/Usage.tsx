import { useEffect, useState } from 'react'
import { api } from '../api'
import styles from './Usage.module.css'

import { cacheRate, type Totals } from './usageReport'
import { useUsage } from './useUsage'

export function Period({ range, setRange, from, setFrom, to, setTo }: ReturnType<typeof useUsage>) {
  return <>
    <select aria-label="Usage period" value={range} onChange={e => setRange(Number(e.target.value))}>
      <option value={1}>Today</option><option value={7}>7 days</option><option value={30}>30 days</option><option value={0}>Custom</option>
    </select>
    {!range && <><input type="date" aria-label="From" value={from} max={to} onChange={e => setFrom(e.target.value)}/>
      <input type="date" aria-label="Through" value={to} min={from} onChange={e => setTo(e.target.value)}/></>}
  </>
}

export function Usage({ workspace, agent, readOnly }: {readOnly?: boolean; workspace?: string; agent?: string}) {
  const usage = useUsage(workspace, agent)
  const { data, error, path } = usage
  return <section className={styles.panel} aria-label="Token usage">
    {workspace && !readOnly && <Budget key={path} path={path} agent={!!agent}/>}
    <strong>Token usage · UTC+8</strong>{' '}
    <Period {...usage} />
    {error ? <p role="alert">Usage unavailable</p> : !data ? <p>Loading…</p> : <>
      <p>Today {data.today.total_tokens.toLocaleString()} · Lifetime {data.lifetime.total_tokens.toLocaleString()}</p>
      <p>{data.calls} requests · {data.failed} unsuccessful or unknown · {data.retries} retries · {data.compaction_calls} compression requests</p>
      <p>Input {data.input_tokens.toLocaleString()} · Cached {data.cached_tokens.toLocaleString()} ({cacheRate(data)}) · Output {data.output_tokens.toLocaleString()} · Reasoning {data.reasoning_tokens.toLocaleString()}</p>
      <small>Missing reports · Usage {data.missing} · Cache {data.missing_cache} · Reasoning {data.missing_reasoning}</small>
      {(['days','workspaces','agents','models','purposes'] as const).map(key => data[key] && <details key={key}>
        <summary>{key}</summary>
        {Object.entries(data[key]).map(([name,t]) => <div key={name}>{name} · Input {t.input_tokens.toLocaleString()} · Output {t.output_tokens.toLocaleString()} · Cached {t.cached_tokens.toLocaleString()} ({cacheRate(t)}) · {t.total_tokens.toLocaleString()} total · {t.calls} requests</div>)}
      </details>)}
    </>}
  </section>
}

type Policy = Record<'daily_tokens'|'run_tokens'|'run_seconds'|'max_agents'|'max_jobs',number>
type BudgetView = { workspace: Policy; agent: Policy; workspace_today: Totals; active_jobs: number }
const labels = {
  daily_tokens: 'Daily tokens', run_tokens: 'Tokens per run', run_seconds: 'Seconds per run',
  max_agents: 'Concurrent Agents', max_jobs: 'Active commands',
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
      <p>Workspace today {view.workspace_today.total_tokens} / {view.workspace.daily_tokens || '∞'} tokens · {view.active_jobs} active commands</p>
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
