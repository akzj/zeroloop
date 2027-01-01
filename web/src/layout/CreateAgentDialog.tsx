import { useProfiles } from '../pages/useProfiles'
import { ProfileSelect } from '../pages/LLMProfiles'
import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { createAgent, editAgent, type Agent } from '../api'
import form from '../pages/Chat.module.css'
import styles from './Workbench.module.css'

export function CreateAgentDialog({ workspace, onDismiss, onCreated, agent }: {
  agent?: Agent
  workspace: string
  onDismiss: () => void
  onCreated: (agent: Agent) => void
}) {
  const profiles = useProfiles(agent?.llm_profile_id)
  const target = profiles.data?.profiles.find(p => p.id === profiles.selected)
  const endpoint = target?.base_url ?? profiles.data?.templates?.find(t => t.model === (target?.preset || target?.model))?.base_url
  const changing = !!agent && !!target && target.id !== agent.llm_profile_id
  const title = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const [name, setName] = useState(agent?.name ?? 'bot')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    const node = dialog.current
    node?.showModal()
    return () => node?.close()
  }, [])

  async function submit(event: FormEvent) {
    event.preventDefault()
    if (busy || !profiles.ready || (agent && !target)) return
    setBusy(true)
    setError(null)
    try {
      const saved = agent && target ? await editAgent(agent, name.trim(), target.id, target.model, endpoint)
        : await createAgent(workspace, name.trim(), profiles.selected)
      onCreated(saved)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not save agent.')
      setBusy(false)
    }
  }

  return (
    <dialog ref={dialog} className={styles.createAgentDialog} aria-labelledby={title} onCancel={event => {
      event.preventDefault()
      if (!busy) onDismiss()
    }}>
      <h2 id={title}>{agent ? 'Edit agent' : 'Create agent'}</h2>
      <p>Workspace: <strong>{workspace}</strong></p>
      <form className={form.form} onSubmit={event => void submit(event)}>
        {agent && <p>Agent ID · <strong>{agent.agent_id}</strong></p>}
        <label className={form.label}>Name
          <input className={form.input} value={name} onChange={event => setName(event.target.value)} disabled={busy}
            required pattern="[a-z][a-z0-9\-]{0,62}" />
        </label>
        <ProfileSelect profiles={profiles} busy={busy} onManage={onDismiss} />
        {changing && <small className={styles.bindingHint}>
          Future requests will send conversation context and tool results to <strong>{endpoint ?? target.model}</strong>.
          In-flight requests may finish on the old profile. Stopped or failed agents still need Resume.
        </small>}
        {error && <p className={form.error} role="alert">{error}</p>}
        <div className={styles.createAgentActions}>
          <button className={styles.addAgent} type="button" disabled={busy} onClick={onDismiss}>Cancel</button>
          <button className={form.button} type="submit" disabled={busy || !profiles.ready || (!!agent && (!target || (!changing && name.trim() === agent.name)))}>
            {agent ? busy ? 'Saving…' : 'Save changes' : busy ? 'Creating…' : 'Create agent'}</button>
        </div>
      </form>
    </dialog>
  )
}
