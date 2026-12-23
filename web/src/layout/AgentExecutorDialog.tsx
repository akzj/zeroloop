import { useEffect, useId, useRef, useState } from 'react'
import { listAgentExecutorAccess, setAgentExecutorAccess, type AgentExecutorPermission } from '../api'
import form from '../pages/Chat.module.css'
import styles from './Workbench.module.css'

function permissionKey(permission: AgentExecutorPermission): string {
  return permission.executor_id + '/' + permission.operation
}

export function AgentExecutorDialog({ workspace, agent, name, onDismiss }: {
  workspace: string
  agent: string
  name: string
  onDismiss: () => void
}) {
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

  async function change(permission: AgentExecutorPermission, enabled: boolean) {
    if (pending) return
    setPending(permissionKey(permission))
    setError(null)
    try {
      const saved = await setAgentExecutorAccess(workspace, agent, permission, enabled)
      setPermissions(entries => entries.map(entry => permissionKey(entry) === permissionKey(saved) ? saved : entry))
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
      <p>{workspace} / {name}</p>
      {loading && <p role="status">Loading permissions…</p>}
      {!loading && !error && permissions.length === 0 &&
        <p>No Executor permissions available. A Center administrator can delegate access to this Workspace.</p>}
      {error && <p role="alert">{error}</p>}
      <ul className={styles.executorPermissions}>
        {permissions.map(permission => {
          const key = permissionKey(permission)
          return (
            <li key={key}>
              <label>
                <input type="checkbox" checked={permission.enabled} disabled={loading || pending !== ''}
                  onChange={event => void change(permission, event.target.checked)} />
                <span><strong>{permission.executor_name}</strong>{' · '}{permission.operation}
                  <small>{permission.executor_id}</small></span>
                {pending === key && <small role="status">Saving…</small>}
              </label>
            </li>
          )
        })}
      </ul>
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
