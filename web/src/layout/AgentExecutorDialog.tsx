import { useEffect, useId, useRef, useState } from 'react'
import { listAgentExecutorAccess, setAgentExecutorAccess, type AgentExecutorPermission } from '../api'
import { active, groupExecutors } from './executorAccess'
import form from '../pages/Chat.module.css'
import styles from './Workbench.module.css'

export function AgentExecutorDialog({ workspace, agent, name, onDismiss }: {
  workspace: string
  agent: string
  name: string
  onDismiss: () => void
}) {
  const [now, setNow] = useState(Date.now)
  const [search, setSearch] = useState('')
  const [showAll, setShowAll] = useState(false)
  const [durations, setDurations] = useState<Record<string, number>>({})
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 5000)
    return () => window.clearInterval(timer)
  }, [])
  const title = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const [permissions, setPermissions] = useState<AgentExecutorPermission[]>([])
  const [loading, setLoading] = useState(true)
  const [pending, setPending] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [refresh, setRefresh] = useState(0)

  useEffect(() => {
    const node = dialog.current
    node?.showModal()
    return () => node?.close()
  }, [])

  useEffect(() => {
    const controller = new AbortController()
    void listAgentExecutorAccess(workspace, agent, controller.signal)
      .then(entries => { if (!controller.signal.aborted) setPermissions(entries) })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) setError(err instanceof Error ? err.message : 'Could not load permissions.')
      })
      .finally(() => { if (!controller.signal.aborted) setLoading(false) })
    return () => controller.abort()
  }, [workspace, agent, refresh])

  const groups = groupExecutors(permissions, now, search)
  const count = groupExecutors(permissions, now).filter(g => g.authorized).length
  const visible = groups.filter(g => showAll || search.trim() || g.authorized || !count)

  async function change(permission: AgentExecutorPermission, enabled: boolean) {
    if (pending) return
    const minutes = enabled ? durations[permission.executor_id] ?? 30 : 0
    if (!enabled && !window.confirm(`Revoke Shell access on ${permission.executor_id}? Queued jobs will be cancelled. Running jobs will not be stopped.`)) return
    if (enabled && !minutes && !permission.user_expires_at && !window.confirm(`Allow Shell commands on ${permission.executor_id} without expiry?`)) return
    setPending(permission.executor_id)
    setError(null)
    try {
      await setAgentExecutorAccess(workspace, agent, permission, enabled, minutes)
      window.dispatchEvent(new CustomEvent('executor-access-changed', { detail: { workspace, agent } }))
      setNow(Date.now())
      setLoading(true)
      setRefresh(value => value + 1)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not save permission.')
    } finally {
      setPending('')
    }
  }

  return (
    <dialog ref={dialog} className={`${styles.createAgentDialog} ${styles.executorDialog}`} aria-labelledby={title}
      onCancel={event => { event.preventDefault(); if (!pending) onDismiss() }}>
      <h2 id={title}>Executor access</h2>
      <p>Granting access lets this Agent run Shell commands on the selected machine.</p>
      <p>{workspace} / {name}</p>
      {loading && <p role="status">Loading permissions…</p>}
      {!loading && !error && permissions.length === 0 &&
        <p>No Executor permissions available. A Center administrator can grant your account access to an Executor.</p>}
      {error && <p role="alert">{error}</p>}
      <div className={styles.accessFilters}>
        <input type="search" className={form.input} placeholder="Search name, ID, environment or purpose" aria-label="Search Executors"
          value={search} onChange={e => setSearch(e.target.value)} />
        <label><input type="checkbox" checked={showAll || !count || !!search.trim()} disabled={!count || !!search.trim()}
          onChange={e => setShowAll(e.target.checked)} /> Show available · {count} authorized</label>
      </div>
      <ul className={styles.executorPermissions}>
        {visible.map(({ entries }) => {
          const permission = entries[0]
          const key = permission.executor_id
          const enabled = active(permission, now)
          const end = permission.expires_at
          const limit = permission.user_expires_at
          const minutes = durations[key] ?? 30
          const disabled = loading || !!pending
          return (
            <li key={permission.executor_id}>
              <strong>{permission.executor_name}</strong> · {permission.environment || 'Unspecified'} · {permission.online ? 'Online' : 'Offline'}
              <small>{permission.executor_id}</small>
              {limit && <small>Your access ends {new Date(limit).toLocaleString()}. Agent access is capped at this time.</small>}
              {permission.purpose && <p>{permission.purpose}</p>}
              <div className={styles.accessRow}>
                <span>Shell<small title={end ? new Date(end).toLocaleString() : undefined}>
                  {!enabled ? end ? 'Expired' : 'Not granted' : end ? `${Math.ceil((Date.parse(end) - now) / 60000)} min left` : 'Permanent'}
                </small></span>
                {(!enabled || (end && end !== limit)) && <>
                  <select className={form.input} disabled={disabled} value={minutes} aria-label={`${permission.executor_id} ${permission.operation} duration`}
                    onChange={e => setDurations({ ...durations, [key]: Number(e.target.value) })}>
                    {[15, 30, 60].map(n => <option key={n} value={n}>{n} min</option>)}
                    <option value={0}>{limit ? 'Until my access ends' : 'Permanent'}</option>
                  </select>
                  <button className={form.button} disabled={disabled} onClick={() => void change(permission, true)}>
                    {!enabled ? 'Grant' : minutes ? 'Extend' : limit ? 'Extend to limit' : 'Make permanent'}
                  </button>
                </>}
                {enabled && <button className={styles.addAgent} disabled={disabled} onClick={() => void change(permission, false)}>Revoke</button>}
              </div>
            </li>
          )
        })}
      </ul>
      {!visible.length && search && <p>No matching Executors.</p>}
      <div className={styles.createAgentActions}>
        <button type="button" className={styles.addAgent} disabled={loading || !!pending} onClick={() => {
          setLoading(true)
          setError(null)
          setRefresh(value => value + 1)
        }}>Refresh</button>
        <button type="button" className={form.button} disabled={!!pending} onClick={onDismiss}>Done</button>
      </div>
    </dialog>
  )
}
