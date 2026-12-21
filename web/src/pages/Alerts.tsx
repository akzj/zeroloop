import { useEffect, useState } from 'react'
import { listAlerts, type AlertEvent } from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

function isForbidden(err: unknown): boolean {
  return err instanceof Error && (err.message === 'forbidden' || err.message.includes('403'))
}

export function Alerts() {
  const [rows, setRows] = useState<AlertEvent[]>([])
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    let cancelled = false
    void listAlerts()
      .then((next) => {
        if (!cancelled) {
          setRows(next)
          setError(null)
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          if (isForbidden(err)) {
            setError('Admin access required (403).')
          } else {
            setError(err instanceof Error ? err.message : 'load failed')
          }
        }
      })
    return () => {
      cancelled = true
    }
  }, [])

  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Alerts</h1>
      <p className={styles.lead}>
        IP policy events. Unknown addresses alert when rules are configured; reject blocks the request;
        suspend is recorded only and never auto-revokes a node.
      </p>
      {error ? <p className={chatStyles.error}>{error}</p> : null}
      {rows.length === 0 && !error ? <p className={styles.lead}>No alerts yet.</p> : null}
      <ul className={chatStyles.list}>
        {rows.map((row) => (
          <li key={row.sequence} className={chatStyles.card}>
            <div className={chatStyles.cardTitle}>
              {row.action} · {row.address}
            </div>
            <p className={styles.lead}>
              {row.at}
              {row.path ? ` · ${row.path}` : ''}
              {row.node_id ? ` · node ${row.node_id}` : ''}
            </p>
          </li>
        ))}
      </ul>
    </section>
  )
}
