import { useState } from 'react'
import { useCatalog } from '../layout/catalog'
import { Budget, Period } from './Usage'
import { useUsage, type Report } from './useUsage'
import { cacheRate, type Totals } from './usageReport'
import css from './UsageDashboard.module.css'

const paths = {
  grid: 'M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z',
  chart: 'M3 3v18h18 M8 16v-5 M13 16V5 M18 16V8',
  tokens: 'M3 7l9-5 9 5-9 5z M3 12l9 5 9-5 M3 17l9 5 9-5',
  calls: 'M2 12h5l4-9 4 18 3-9h4',
  cache: 'M4 5a8 3 0 1 0 16 0 8 3 0 1 0-16 0v14a8 3 0 0 0 16 0V5 M4 12a8 3 0 0 0 16 0',
  failed: 'M12 3L2 21h20z M12 9v5 M12 17v.1',
  clock: 'M22 12a10 10 0 1 0-20 0 10 10 0 1 0 20 0 M12 6v6l4 2',
}
export function Icon({ name }: { name: keyof typeof paths }) {
  return <svg aria-hidden="true" width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor"
    strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round"><path d={paths[name]} /></svg>
}

export function UsageDashboard() {
  const { rows, error } = useCatalog()
  const [workspace, select] = useState('')
  const usage = useUsage(workspace, undefined, 7)
  return <section className={css.dashboard} aria-label="Token usage">
    <div className={css.controls}>
      <select aria-label="Usage scope" value={workspace} onChange={e => select(e.target.value)}>
        <option value="">All workspaces</option>
        {rows.map(({ workspace: w }) => <option key={w.id} value={w.id}>{w.id}</option>)}
      </select>
      <Icon name="clock" /><Period {...usage} />
      <small>UTC+8 · Refresh 30s</small>
    </div>
    {error && <p role="alert">{error}</p>}
    {usage.error ? <p role="alert">Usage unavailable</p> : usage.data ? <Overview data={usage.data} /> : <p role="status">Loading…</p>}
    {workspace && <Budget key={usage.path} path={usage.path} agent={false} />}
  </section>
}

const number = (value: number) => value.toLocaleString('en-US')
const dimensions = ['workspaces', 'agents', 'models', 'purposes'] as const

export function Overview({ data }: { data: Report }) {
  const metrics = [
    ['tokens', 'Total tokens', number(data.total_tokens), `Today ${number(data.today.total_tokens)} · Lifetime ${number(data.lifetime.total_tokens)}`],
    ['calls', 'Requests', number(data.calls), `${number(data.compaction_calls)} compression requests`],
    ['cache', 'Cache hit rate', cacheRate(data), `${number(data.cached_tokens)} cached tokens`],
    ['failed', 'Failed or unknown', number(data.failed), `${number(data.retries)} retries`],
  ] as const
  const days = Object.entries(data.days ?? {}).sort(([a], [b]) => a.localeCompare(b))
  return <>
    <div className={css.metrics}>
      {metrics.map(([icon, label, value, detail]) => <div className={css.panel} key={icon}>
        <h2><Icon name={icon} />{label}</h2><strong>{value}</strong><small>{detail}</small>
      </div>)}
    </div>
    {(data.missing + data.missing_cache + data.missing_reasoning > 0) && <div className={css.notice}>
      Missing reports · Usage {data.missing} · Cache {data.missing_cache} · Reasoning {data.missing_reasoning}
    </div>}
    {!data.calls && !days.length ? <div className={css.panel}>No usage for this period.</div> : <>
      {days.length > 0 && <Daily days={days} data={data} />}
      <div className={css.groups}>
        {dimensions.map(key => data[key] && <Breakdown key={key} label={key} entries={data[key]} total={data.total_tokens} />)}
      </div>
    </>}
  </>
}

function Detail({ entry }: { entry: Totals }) {
  return <div className={css.detail}>
    <span>Input {number(entry.input_tokens)}</span><span>Output {number(entry.output_tokens)}</span>
    <span>Cached {number(entry.cached_tokens)} ({cacheRate(entry)})</span>
    <span>Reasoning {number(entry.reasoning_tokens)}</span><span>{number(entry.calls)} requests</span>
  </div>
}

function Daily({ days, data }: { days: [string, Totals][]; data: Report }) {
  const [selected, setSelected] = useState('')
  const [date, entry] = days.find(([name]) => name === selected) ?? days[days.length - 1]
  const peak = days.reduce((max, [, t]) => Math.max(max, t.input_tokens + t.output_tokens), 1)
  return <section className={css.panel}>
    <div className={css.legend}>
      <h2><Icon name="chart" />Tokens by active day</h2>
      <span>Input {number(data.input_tokens)}</span><span>Output {number(data.output_tokens)}</span>
        <small>Reasoning {number(data.reasoning_tokens)}</small>
    </div>
    <div className={css.plot}>
      {days.map(([name, t]) => <button type="button" key={name} aria-pressed={name === date}
        aria-label={`${name}: ${number(t.total_tokens)} tokens`} onClick={() => setSelected(name)}>
        <span className={css.column}>
          <i style={{ height: `${100 * t.output_tokens / peak}%` }} />
          <i style={{ height: `${100 * t.input_tokens / peak}%` }} />
        </span>
        {name.slice(5)}
      </button>)}
    </div>
    <div className={css.selection}>{date} · {number(entry.total_tokens)} tokens<Detail entry={entry} /></div>
  </section>
}

function Breakdown({ label, entries, total }: { label: string; entries: Record<string, Totals>; total: number }) {
  const ranked = Object.entries(entries).sort(([, a], [, b]) => b.total_tokens - a.total_tokens)
  return <section className={css.panel}>
    <h2>{label}<small>Tokens · Share</small></h2>
    {ranked.map(([name, t]) => {
      const share = total ? 100 * t.total_tokens / total : 0
      return <details key={name}>
        <summary>
          <span className={css.row}><span>{name}</span><b>{number(t.total_tokens)}</b>
            <small>{share > 0 && share < 0.1 ? '<0.1' : share.toFixed(1)}%</small></span>
          <span className={css.track}><i style={{ width: `${Math.min(100, share)}%` }} /></span>
        </summary>
        <Detail entry={t} />
      </details>
    })}
  </section>
}
