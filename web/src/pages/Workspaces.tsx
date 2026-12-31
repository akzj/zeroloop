import { useProfiles } from './useProfiles'
import { ProfileSelect, ProfileSettings } from './LLMProfiles'
import { useState, type FormEvent } from 'react'
import { Usage } from './Usage'
import { createAgent, createWorkspace } from '../api'
import { useCatalog } from '../layout/catalog'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

export function Workspaces() {
  const profiles = useProfiles()
  const { rows, reload, error: catalogError } = useCatalog()
  const [error, setError] = useState<string | null>(null)
  const [usageWs, setUsageWs] = useState('')
  const [wsId, setWsId] = useState('')
  const [agentWs, setAgentWs] = useState('')
  const [agentId, setAgentId] = useState('')
  const [agentName, setAgentName] = useState('bot')
  const targetWorkspace = agentWs || rows[0]?.workspace.id || ''

  async function onCreateWorkspace(e: FormEvent) {
    e.preventDefault()
    setError(null)
    try {
      await createWorkspace(wsId.trim())
      setWsId('')
      await reload()
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'create workspace failed')
    }
  }

  async function onCreateAgent(e: FormEvent) {
    e.preventDefault()
    setError(null)
    try {
      if (!profiles.ready) return
      await createAgent(targetWorkspace, agentId.trim(), agentName.trim(), profiles.selected)
      setAgentId('')
      await reload()
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'create agent failed')
    }
  }

  return (
    <section className={`${styles.page} ${chatStyles.management}`}>
      <h1 className={styles.title}>Workspaces</h1>
      {(error || catalogError) && <p className={chatStyles.error} role="alert">{error || catalogError}</p>}

      <ProfileSettings profiles={profiles} />
      <label>Usage scope <select value={usageWs} onChange={e => setUsageWs(e.target.value)}>
        <option value="">All workspaces</option>
        {rows.map(({ workspace }) => <option key={workspace.id}>{workspace.id}</option>)}
      </select></label>
      <Usage key={usageWs} workspace={usageWs} />
      <form className={chatStyles.form} onSubmit={(e) => void onCreateWorkspace(e)}>
        <label className={chatStyles.label}>
          Workspace id
          <input
            className={chatStyles.input}
            value={wsId}
            onChange={(e) => setWsId(e.target.value)}
            placeholder="demo"
            required
            pattern="[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}"
          />
        </label>
        <button className={chatStyles.button} type="submit">
          Create workspace
        </button>
      </form>

      <form className={chatStyles.form} onSubmit={(e) => void onCreateAgent(e)}>
        <label className={chatStyles.label}>
          Workspace
          <select
            className={chatStyles.input}
            value={targetWorkspace}
            onChange={(e) => setAgentWs(e.target.value)}
            required
          >
            <option value="" disabled>
              Select…
            </option>
            {rows.map(({ workspace }) => (
              <option key={workspace.id} value={workspace.id}>
                {workspace.id}
              </option>
            ))}
          </select>
        </label>
        <label className={chatStyles.label}>
          Agent id
          <input
            className={chatStyles.input}
            value={agentId}
            onChange={(e) => setAgentId(e.target.value)}
            placeholder="agent"
            required
            pattern="[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}"
          />
        </label>
        <label className={chatStyles.label}>
          Name
          <input
            className={chatStyles.input}
            value={agentName}
            onChange={(e) => setAgentName(e.target.value)}
            required
            pattern="[a-z][a-z0-9-]{0,62}"
          />
        </label>
        <ProfileSelect profiles={profiles} />
        <button className={chatStyles.button} type="submit" disabled={!profiles.ready}>
          Create agent
        </button>
      </form>

    </section>
  )
}
