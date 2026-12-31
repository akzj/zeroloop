import { useProfiles } from './useProfiles'
import { ProfileSelect } from './LLMProfiles'
import { useState, type FormEvent } from 'react'
import { Link, Navigate, useLocation, useSearchParams } from 'react-router-dom'
import { UsageDashboard, Icon } from './UsageDashboard'
import dashboard from './UsageDashboard.module.css'
import { createAgent, createWorkspace } from '../api'
import { useCatalog } from '../layout/catalog'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

export function Workspaces() {
  const [params] = useSearchParams()
  const { hash } = useLocation()
  if (hash === '#llm-profiles') return <Navigate to="/app/profile" replace />
  const usage = params.get('tab') === 'usage'
  return (
    <section data-view="workspaces" className={`${styles.page} ${chatStyles.management}`}>
      <h1 className={styles.title}>Workspaces</h1>
      <nav className={dashboard.tabs} aria-label="Workspace views">
        <Link to="." aria-current={!usage ? 'page' : undefined}><Icon name="grid" />Manage</Link>
        <Link to="?tab=usage" aria-current={usage ? 'page' : undefined}><Icon name="chart" />Usage</Link>
      </nav>
      {usage ? <UsageDashboard /> : <Management />}
    </section>
  )
}

function Management() {
  const profiles = useProfiles()
  const { rows, reload, error: catalogError } = useCatalog()
  const [error, setError] = useState<string | null>(null)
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
    <>
      {(error || catalogError) && <p className={chatStyles.error} role="alert">{error || catalogError}</p>}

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

    </>
  )
}
