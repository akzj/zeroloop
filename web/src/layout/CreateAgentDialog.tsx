import { available, useProfiles } from '../pages/useProfiles'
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
  const [enabled, setEnabled] = useState(!!agent?.child_profile_id)
  const [child, setChild] = useState(agent?.child_profile_id ?? '')
  const [share, setShare] = useState(!!agent?.share_executors)
  const options = profiles.data?.profiles.filter(p => available(profiles.data!, p)) ?? []
  const teamChanged = (enabled ? child : '') !== (agent?.child_profile_id ?? '') || (enabled && share) !== !!agent?.share_executors
  const invalidTeam = enabled && !options.some(p => p.id === child)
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
    if (busy || invalidTeam || !profiles.ready || (agent && !target)) return
    setBusy(true)
    setError(null)
    try {
      const team = teamChanged ? { child_profile_id: enabled ? child : '', share_executors: enabled && share } : undefined
      const saved = agent && target ? await editAgent(agent, name.trim(), target.id, target.model, endpoint, team)
        : await createAgent(workspace, name.trim(), profiles.selected, undefined, team)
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
        {agent?.parent_agent_id ? <small>Sub-agent of {agent.parent_agent_id} · Cannot delegate</small> :
          profiles.data?.enabled && <fieldset className={styles.team} disabled={busy}>
            <label><input type="checkbox" checked={enabled} onChange={e => setEnabled(e.target.checked)} /> Multi-agent</label>
            {enabled && <>
              <label className={form.label}>Sub-agent profile
                <select className={form.input} value={child} required onChange={e => setChild(e.target.value)}>
                  <option value="" disabled>Choose a profile…</option>
                  {options.map(p => <option key={p.id} value={p.id}>{p.id} · {p.model}</option>)}
                </select>
              </label>
              <small>Sub-agents run independently and incur model costs. Tasks and reports are stored as plain text in this workspace.</small>
              <label><input type="checkbox" checked={share} onChange={e => setShare(e.target.checked)} /> Share current and future Executor grants</label>
              {share && <small>Applies to children with this profile. A child’s explicit grant or denial takes precedence.</small>}
            </>}
            {!enabled && agent?.child_profile_id && <small>Disabling stops delegation, reports and shared access. Existing sub-agents and running commands continue independently.</small>}
          </fieldset>}
        {changing && <small className={styles.bindingHint}>
          Future requests will send conversation context and tool results to <strong>{endpoint ?? target.model}</strong>.
          In-flight requests may finish on the old profile. Stopped or failed agents still need Resume.
        </small>}
        {error && <p className={form.error} role="alert">{error}</p>}
        <div className={styles.createAgentActions}>
          <button className={styles.addAgent} type="button" disabled={busy} onClick={onDismiss}>Cancel</button>
          <button className={form.button} type="submit" disabled={busy || invalidTeam || !profiles.ready || (!!agent && (!target || (!changing && !teamChanged && name.trim() === agent.name)))}>
            {agent ? busy ? 'Saving…' : 'Save changes' : busy ? 'Creating…' : 'Create agent'}</button>
        </div>
      </form>
    </dialog>
  )
}
