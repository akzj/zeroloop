import { useProfiles } from '../pages/useProfiles'
import { ProfileSelect } from '../pages/LLMProfiles'
import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { createAgent, type Agent } from '../api'
import form from '../pages/Chat.module.css'
import styles from './Workbench.module.css'

export function CreateAgentDialog({ workspace, onDismiss, onCreated }: {
  workspace: string
  onDismiss: () => void
  onCreated: (agent: Agent) => void
}) {
  const profiles = useProfiles()
  const title = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const [id, setId] = useState('')
  const [name, setName] = useState('bot')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    const node = dialog.current
    node?.showModal()
    return () => node?.close()
  }, [])

  async function submit(event: FormEvent) {
    event.preventDefault()
    if (busy || !profiles.ready) return
    setBusy(true)
    setError(null)
    try {
      const created = await createAgent(workspace, id.trim(), name.trim(), profiles.selected)
      onCreated(created)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not create agent.')
      setBusy(false)
    }
  }

  return (
    <dialog ref={dialog} className={styles.createAgentDialog} aria-labelledby={title} onCancel={event => {
      event.preventDefault()
      if (!busy) onDismiss()
    }}>
      <h2 id={title}>Create agent</h2>
      <p>Workspace: <strong>{workspace}</strong></p>
      <form className={form.form} onSubmit={event => void submit(event)}>
        <label className={form.label}>Agent id
          <input className={form.input} value={id} onChange={event => setId(event.target.value)} disabled={busy}
            placeholder="agent" required pattern="[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}" />
        </label>
        <label className={form.label}>Name
          <input className={form.input} value={name} onChange={event => setName(event.target.value)} disabled={busy}
            required pattern="[a-z][a-z0-9\-]{0,62}" />
        </label>
        <ProfileSelect profiles={profiles} busy={busy} onManage={onDismiss} />
        {error && <p className={form.error} role="alert">{error}</p>}
        <div className={styles.createAgentActions}>
          <button className={styles.addAgent} type="button" disabled={busy} onClick={onDismiss}>Cancel</button>
          <button className={form.button} type="submit" disabled={busy || !profiles.ready}>{busy ? 'Creating…' : 'Create agent'}</button>
        </div>
      </form>
    </dialog>
  )
}
