import { useEffect, useId, useRef, useState } from 'react'
import { listAgentExecutorAccess, setAgentExecutorAccess, type AgentExecutorPermission } from '../api'
import { active, emptyFilters, filterExecutors, groupExecutors } from './executorAccess'
import styles from './Workbench.module.css'

export function AgentExecutorDialog({ workspace, agent, name, onDismiss }: {
  workspace: string
  agent: string
  name: string
  onDismiss: () => void
}) {
  const [now, setNow] = useState(Date.now)
  const [filters, setFilters] = useState(emptyFilters)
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

  const groups = groupExecutors(permissions, now)
  const count = groups.filter(g => g.authorized).length
  const environments = [...new Set(groups.map(g => g.entries[0].environment || ''))].sort()
  const visible = filterExecutors(groups, filters)
  const filtering = Object.values(filters).some(Boolean)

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
      <header className={styles.accessHeader}>
        <h2 id={title}>Executor access</h2>
        <span>{count} authorized</span>
      </header>
      <p>{workspace} / <strong>{name}</strong> · Grants allow Shell commands.</p>
      <div className={styles.accessFilters}>
        <input type="search" placeholder="Search name, ID, environment or purpose" aria-label="Search Executors"
          value={filters.search} onChange={e => setFilters({ ...filters, search: e.target.value })} />
        <select aria-label="Authorization status" value={filters.access} onChange={e => setFilters({ ...filters, access: e.target.value })}>
          <option value="">All access</option><option value="authorized">Authorized</option><option value="ungranted">Not granted</option>
        </select>
        <select aria-label="Connection status" value={filters.connection} onChange={e => setFilters({ ...filters, connection: e.target.value })}>
          <option value="">All states</option><option value="online">Online</option><option value="offline">Offline</option>
        </select>
        <select aria-label="Environment" value={filters.environment} onChange={e => setFilters({ ...filters, environment: e.target.value })}>
          <option value="">All environments</option>
          {environments.map(env => <option key={env} value={env ? `env:${env}` : 'unspecified'}>{env || 'Unspecified'}</option>)}
          {filters.environment && !environments.some(env => (env ? `env:${env}` : 'unspecified') === filters.environment) &&
            <option value={filters.environment}>{filters.environment === 'unspecified' ? 'Unspecified' : filters.environment.slice(4)} (unavailable)</option>}
        </select>
      </div>
      {loading && !groups.length && <p role="status">Loading permissions…</p>}
      {!loading && !error && !visible.length && <p role="status">{groups.length ? 'No matching Executors.' : 'No Executors available. Ask an administrator to grant you access.'}</p>}
      {error && <p role="alert">{error}</p>}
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
              <div className={styles.machine}>
                <div className={styles.machineTitle}>
                  <strong>{permission.executor_name || key}</strong>
                  {permission.environment && <span>{permission.environment}</span>}
                  <span data-online={permission.online}>{permission.online ? 'Online' : 'Offline'}</span>
                </div>
                <div className={styles.machineMeta}>
                  <span data-authorized={enabled} title={end ? new Date(end).toLocaleString() : undefined}>
                    {!enabled ? end ? 'Expired' : 'Not granted' : end ? `${Math.ceil((Date.parse(end) - now) / 60000)} min left` : 'Permanent'}
                  </span>
                  {permission.purpose && <> · {permission.purpose}</>}
                  {permission.executor_name && permission.executor_name !== key && <> · {key}</>}
                </div>
                {limit && <small>Access limited to {new Date(limit).toLocaleString()}</small>}
              </div>
              <div className={styles.accessRow}>
                {(!enabled || (end && end !== limit)) && <>
                  <select disabled={disabled} value={minutes} aria-label={`${permission.executor_id} ${permission.operation} duration`}
                    onChange={e => setDurations({ ...durations, [key]: Number(e.target.value) })}>
                    {[15, 30, 60].map(n => <option key={n} value={n}>{n} min</option>)}
                    <option value={0}>{limit ? 'Until limit' : 'Permanent'}</option>
                  </select>
                  <button className={styles.primary} disabled={disabled} onClick={() => void change(permission, true)}>
                    {!enabled ? 'Grant' : minutes ? 'Extend' : limit ? 'Extend to limit' : 'Make permanent'}
                  </button>
                </>}
                {enabled && <button className={styles.revoke} disabled={disabled} onClick={() => void change(permission, false)}>Revoke</button>}
              </div>
            </li>
          )
        })}
      </ul>
      <footer className={styles.accessFooter}>
        <span aria-live="polite">{visible.length} / {groups.length} Executors</span>
        {filtering && <button onClick={() => setFilters(emptyFilters)}>Clear filters</button>}
        <button type="button" disabled={loading || !!pending} onClick={() => {
          setLoading(true)
          setError(null)
          setRefresh(value => value + 1)
        }}>{loading ? 'Loading…' : 'Refresh'}</button>
        <button type="button" className={styles.primary} disabled={!!pending} onClick={onDismiss}>Done</button>
      </footer>
    </dialog>
  )
}
