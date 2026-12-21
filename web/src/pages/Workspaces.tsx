import { useEffect, useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import {
  createAgent,
  createWorkspace,
  listAgents,
  listWorkspaces,
  type Agent,
  type Workspace,
} from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

type Row = {
  workspace: Workspace
  agents: Agent[]
}

export function Workspaces() {
  const [rows, setRows] = useState<Row[]>([])
  const [error, setError] = useState<string | null>(null)
  const [wsId, setWsId] = useState('')
  const [agentWs, setAgentWs] = useState('')
  const [agentId, setAgentId] = useState('')
  const [agentName, setAgentName] = useState('bot')

  async function reload() {
    const workspaces = await listWorkspaces()
    const next: Row[] = []
    for (const workspace of workspaces) {
      const agents = await listAgents(workspace.id)
      next.push({ workspace, agents })
    }
    setRows(next)
    if (!agentWs && workspaces[0]) {
      setAgentWs(workspaces[0].id)
    }
  }

  useEffect(() => {
    let cancelled = false
    void reload()
      .then(() => {
        if (!cancelled) setError(null)
      })
      .catch((err: unknown) => {
        if (!cancelled) setError(err instanceof Error ? err.message : 'load failed')
      })
    return () => {
      cancelled = true
    }
  }, [])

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
      await createAgent(agentWs.trim(), agentId.trim(), agentName.trim())
      setAgentId('')
      await reload()
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'create agent failed')
    }
  }

  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Workspaces</h1>
      <p className={styles.lead}>Create a workspace and agent, then open the chat transcript.</p>
      {error ? <p className={chatStyles.error}>{error}</p> : null}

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
            value={agentWs}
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
        <button className={chatStyles.button} type="submit">
          Create agent
        </button>
      </form>

      <ul className={chatStyles.list}>
        {rows.map(({ workspace, agents }) => (
          <li key={workspace.id} className={chatStyles.card}>
            <div className={chatStyles.cardTitle}>{workspace.id}</div>
            {agents.length === 0 ? (
              <p className={styles.lead}>No agents yet.</p>
            ) : (
              <ul className={chatStyles.list}>
                {agents.map((agent) => (
                  <li key={agent.agent_id}>
                    <Link
                      className={chatStyles.link}
                      to={`/app/workspaces/${encodeURIComponent(workspace.id)}/agents/${encodeURIComponent(agent.agent_id)}`}
                    >
                      {agent.name} ({agent.agent_id})
                    </Link>
                  </li>
                ))}
              </ul>
            )}
          </li>
        ))}
      </ul>
    </section>
  )
}
