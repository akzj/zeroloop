import { useEffect, useState } from 'react'
import { fetchStatus, type RuntimeStatus } from '../api'
import page from './Page.module.css'
import styles from './Status.module.css'

const number = new Intl.NumberFormat('en-US')
const millis = (us: number) => (us / 1000).toFixed(3)

function Counts({ values }: { values: Record<string, number> }) {
  return <dl className={styles.counts}>
    {Object.entries(values).map(([label, value]) =>
      <div key={label}><dt>{label}</dt><dd>{number.format(value)}</dd></div>)}
  </dl>
}

export function Snapshot({ data }: { data: RuntimeStatus }) {
  const { center, event_bus: bus, store_rpc: rpc } = data
  const operations = Object.entries(rpc).sort(([a, x], [b, y]) =>
    y.errors - x.errors || y.calls - x.calls || a.localeCompare(b))
  return <>
    <section className={styles.panel}>
      <div className={styles.row}>
        <h2>Center · {data.center_id}</h2>
        <span className={center.stream_online ? styles.live : styles.warning}>
          {center.stream_online ? '● Stream connected' : '● Stream offline · polling'}
        </span>
      </div>
      <Counts values={{
        Executors: center.executor_connections, 'Worker relays': center.worker_relays,
        'Chat streams': center.chat_streams, 'Active dispatches': center.active_dispatches,
      }} />
      <p>{number.format(center.events_received)} events received · {number.format(center.stream_connections)} stream connections since startup</p>
    </section>
    <section className={styles.panel}>
      <h2>Node identity checks</h2>
      <Counts values={{
        Batches: data.node_checks.batches,
        'Invalid connections closed': data.node_checks.invalid_disconnects,
        'Closed on lookup failure': data.node_checks.unavailable_disconnects,
      }} />
      <p>Slowest batch including retries · {millis(data.node_checks.max_us)} ms</p>
    </section>
    <section className={styles.panel}>
      <h2>Store event bus</h2>
      {bus ? <>
      <Counts values={{ Subscribers: bus.subscribers, Published: bus.published, 'Dropped deliveries': bus.dropped }} />
      <p className={bus.dropped ? styles.warning : undefined}>
        {bus.dropped ? 'At least one subscriber queue filled since Store startup. Check consumer latency.' : 'Shared across all Center instances.'}
      </p>
      </> : <p className={styles.warning}>Event bus metrics unavailable. Showing local Center metrics.</p>}
    </section>
    <section className={styles.panel}>
      <h2>Store RPC</h2>
      <p>Totals for this Center since startup. Listed by errors, then calls. Not found is counted separately.</p>
      <div className={styles.scroll} tabIndex={0} role="region" aria-label="Store RPC metrics">
        <table>
          <thead><tr>{['Operation', 'Calls', 'Errors', 'Not found', 'Mean ms', 'Max ms'].map(title =>
            <th scope="col" key={title}>{title}</th>)}</tr></thead>
          <tbody>{operations.map(([name, op]) => <tr key={name}>
            <th scope="row">{name}</th>
            <td>{number.format(op.calls)}</td>
            <td className={op.errors ? styles.warning : undefined}>{number.format(op.errors)}</td>
            <td>{number.format(op.not_found)}</td>
            <td>{op.calls ? millis(op.total_us / op.calls) : '—'}</td>
            <td>{op.calls ? millis(op.max_us) : '—'}</td>
          </tr>)}</tbody>
        </table>
      </div>
      {!operations.length && <p>No calls recorded.</p>}
    </section>
  </>
}

export function Status() {
  const [sample, setSample] = useState<{ data: RuntimeStatus; at: Date }>()
  const [failed, setFailed] = useState(false)
  const [auto, setAuto] = useState(true)
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    let active: AbortController | undefined
    let timer: number | undefined
    function stop() {
      window.clearTimeout(timer)
      active?.abort()
    }
    async function update() {
      stop()
      if (document.hidden) return
      active = new AbortController()
      const { signal } = active
      try {
        const data = await fetchStatus(signal)
        if (!signal.aborted) {
          setSample({ data, at: new Date() })
          setFailed(false)
        }
      } catch {
        if (!signal.aborted) {
          setSample(undefined)
          setFailed(true)
        }
      } finally {
        if (auto && !signal.aborted) timer = window.setTimeout(update, 10000)
      }
    }
    document.addEventListener('visibilitychange', update)
    void update()
    return () => {
      stop()
      document.removeEventListener('visibilitychange', update)
    }
  }, [auto, revision])

  return <section className={page.page}>
    <div className={styles.row}>
      <h1 className={page.title}>Runtime status</h1>
      <div className={styles.controls}>
        <label><input type="checkbox" checked={auto} onChange={e => setAuto(e.target.checked)} /> Every 10s</label>
        <button type="button" onClick={() => setRevision(n => n + 1)}>Refresh</button>
      </div>
    </div>
    {failed ? <p role="alert" className={styles.warning}>Status unavailable. Check administrator access and Store connectivity.</p> :
      sample ? <>
        <small className={styles.time}>Last updated {sample.at.toLocaleTimeString()}</small>
        <Snapshot data={sample.data} />
      </> : <p role="status">Loading status…</p>}
  </section>
}
