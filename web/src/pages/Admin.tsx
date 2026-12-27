import { useEffect, useState, type FormEvent } from 'react'
import { saveExecutorProfile, changeExecutionPolicy, getExecutionPolicy, type ExecutionPolicy, type PolicyEntry } from '../api'
import styles from './Page.module.css'
import form from './Chat.module.css'

function entryScope(entry: PolicyEntry) {
  if (entry.kind === 'delegation') return { ...entry.value, agent_id: '' }
  const r = entry.value.request
  return { user: r.User, workspace_id: r.WorkspaceID, agent_id: r.AgentID, executor_id: r.ExecutorID, operation: r.Operation }
}

function policyFormEntry(kind: PolicyEntry['kind'], data: FormData): PolicyEntry {
  const value = (name: string) => String(data.get(name) ?? '').trim()
  const user = { Issuer: value('issuer'), ID: value('subject') }
  const workspace = value('workspace')
  const executor = value('executor')
  const operation = value('operation')
  if (kind === 'delegation') {
    return { kind, value: { user, workspace_id: workspace, executor_id: executor, operation } }
  }
  return { kind, value: {
    request: { User: user, WorkspaceID: workspace, AgentID: value('agent'), ExecutorID: executor, Operation: operation },
    user_allows: data.has('user_allows'),
    agent_allows: data.has('agent_allows'),
    executor_allows: data.has('executor_allows'),
  } }
}

function policyError(err: unknown): string {
  return err instanceof Error ? err.message : 'Could not manage execution policy.'
}

export function Admin() {
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(true)
  const [filters, setFilters] = useState<Record<string, string>>({})
  const [cursors, setCursors] = useState([0])
  const [refresh, setRefresh] = useState(0)
  const [policy, setPolicy] = useState<ExecutionPolicy | null>(null)
  const [kind, setKind] = useState<PolicyEntry['kind']>('delegation')
  const [editing, setEditing] = useState<PolicyEntry | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    void getExecutionPolicy(filters, cursors.at(-1) ?? 0, signal)
      .then(result => { if (!signal.aborted) setPolicy(result) })
      .catch((err: unknown) => { if (!signal.aborted) setError(policyError(err)) })
      .finally(() => { if (!signal.aborted) setBusy(false) })
    return () => controller.abort()
  }, [refresh, filters, cursors])

  function reload() {
    setBusy(true)
    setError(null)
    setRefresh(value => value + 1)
  }

  async function change(action: 'create' | 'update' | 'delete', entry: PolicyEntry, expected?: number) {
    setBusy(true)
    setError(null)
    try {
      await changeExecutionPolicy(action, entry, expected)
      setCursors([0])
      setEditing(null)
      reload()
    } catch (err) {
      setError(policyError(err))
      setBusy(false)
    }
  }

  async function saveProfile(event: FormEvent<HTMLFormElement>, id: string, revision: number) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    setBusy(true)
    setError(null)
    try {
      await saveExecutorProfile(id, { revision, environment: String(data.get('environment')), purpose: String(data.get('purpose')) })
      reload()
    } catch (err) {
      setError(policyError(err))
      setBusy(false)
    }
  }

  function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    void change(editing ? 'update' : 'create', policyFormEntry(kind, new FormData(event.currentTarget)), editing?.value.revision)
  }

  const scope = editing ? entryScope(editing) : undefined
  const grant = editing?.kind === 'grant' ? editing.value : undefined
  const entries: PolicyEntry[] = [
    ...(policy?.delegations.map(value => ({ kind: 'delegation' as const, value })) ?? []),
    ...(policy?.grants.map(value => ({ kind: 'grant' as const, value })) ?? []),
  ]

  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Admin</h1>
      <p><a href="/v1/admin/enrollment">Manage node enrollment and encryption keys</a></p>
      <h2 className={form.cardTitle}>Executor policy</h2>
      {error && <p className={form.error} role="alert">{error}</p>}
      {policy && (
        <form key={JSON.stringify([kind, scope])} className={form.form} onSubmit={save}>
          <label className={form.label}>Rule type
            <select className={form.input} value={kind} disabled={busy || !!editing}
              onChange={event => setKind(event.target.value === 'grant' ? 'grant' : 'delegation')}>
              <option value="delegation">Workspace delegation</option>
              <option value="grant">Direct Agent grant</option>
            </select>
          </label>
          <label className={form.label}>OIDC issuer
            <input className={form.input} name="issuer" required maxLength={2048} readOnly={!!editing} defaultValue={scope?.user.Issuer} />
          </label>
          <label className={form.label}>Subject ID
            <input className={form.input} name="subject" required maxLength={255} readOnly={!!editing} defaultValue={scope?.user.ID} />
          </label>
          <label className={form.label}>Workspace ID
            <input className={form.input} name="workspace" required maxLength={128} readOnly={!!editing} defaultValue={scope?.workspace_id} />
          </label>
          {kind === 'grant' && <label className={form.label}>Agent ID
            <input className={form.input} name="agent" required maxLength={128} readOnly={!!editing} defaultValue={scope?.agent_id} />
          </label>}
          <label className={form.label}>Executor ID
            <input className={form.input} name="executor" required maxLength={128} readOnly={!!editing} defaultValue={scope?.executor_id} />
          </label>
          <label className={form.label}>Operation
            {kind === 'grant'
              ? <input className={form.input} name="operation" required maxLength={128} readOnly={!!editing} defaultValue={scope?.operation ?? 'shell'} />
              : <select className={form.input} name="operation" defaultValue="shell"><option value="shell">Shell</option><option value="task">Task</option></select>}
          </label>
          {kind === 'grant' && <>
            <label><input type="checkbox" name="user_allows" defaultChecked={grant?.user_allows ?? true} /> User allows</label>
            <label><input type="checkbox" name="agent_allows" defaultChecked={grant?.agent_allows ?? true} /> Agent allows</label>
            <label><input type="checkbox" name="executor_allows" defaultChecked={grant?.executor_allows ?? true} /> Executor allows</label>
          </>}
          <button className={form.button} type="submit" disabled={busy}>{editing ? 'Save grant' : 'Add rule'}</button>
          {editing && <button className={form.button} type="button" disabled={busy} onClick={() => setEditing(null)}>Cancel</button>}
        </form>
      )}
      <p><button className={form.button} type="button" disabled={busy} onClick={() => { setEditing(null); reload() }}>Refresh rules</button></p>
      <form className={form.form} onSubmit={event => {
        event.preventDefault()
        const data = new FormData(event.currentTarget)
        setFilters(Object.fromEntries([...data].map(([key, value]) => [key, String(value).trim()]).filter(([, value]) => value)))
        setBusy(true)
        setError(null)
        setCursors([0])
      }}>
        <label className={form.label}>Filter by Workspace<input className={form.input} name="workspace_id" /></label>
        <label className={form.label}>Executor<input className={form.input} name="executor_id" /></label>
        <button className={form.button} type="submit" disabled={busy}>Filter rules</button>
      </form>
      <div className={form.form}>
        <button className={form.button} type="button" disabled={busy || cursors.length === 1} onClick={() => {
          setBusy(true)
          setCursors(current => current.slice(0, -1))
        }}>Previous page</button>
        <button className={form.button} type="button" disabled={busy || !policy?.next} onClick={() => {
          const next = policy?.next
          if (!next) return
          setBusy(true)
          setCursors(current => [...current, next])
        }}>Next page</button>
      </div>
      {busy && <p role="status">Updating policy…</p>}
      {policy && entries.length === 0 && <p>No policy rules.</p>}
      {policy?.profiles && <details>
        <summary>Executor environments &amp; purposes · current policy page</summary>
        <p>Shared across all Agents. Describe the environment and service, not credentials or instructions.</p>
        {Object.entries(policy.profiles).map(([id, profile]) => (
          <form className={form.form} key={`${id}/${profile.revision}`} onSubmit={e => void saveProfile(e, id, profile.revision)}>
            <strong>{id}</strong>
            <label className={form.label}>Environment
              <input className={form.input} name="environment" defaultValue={profile.environment} placeholder="Production" />
            </label>
            <label className={form.label}>Purpose
              <input className={form.input} name="purpose" defaultValue={profile.purpose} placeholder="Orders API · East region" />
            </label>
            <button className={form.button} disabled={busy}>Save profile</button>
          </form>
        ))}
      </details>}
      <ul>
        {entries.map(entry => {
          const s = entryScope(entry)
          const access = entry.kind === 'grant'
            ? entry.value.user_allows && entry.value.agent_allows && entry.value.executor_allows ? 'Allowed' : 'Denied'
            : 'Delegated'
          return (
            <li key={JSON.stringify([entry.kind, s])}>
              <p><strong>{s.workspace_id}{s.agent_id && ` / ${s.agent_id}`}</strong>{' · '}{s.executor_id}{' · '}{s.operation}{' · '}{access}
                <br /><small>{s.user.ID} ({s.user.Issuer})</small>
              </p>
              {entry.kind === 'grant' && <button className={form.button} type="button" disabled={busy} onClick={() => {
                setKind('grant')
                setEditing(entry)
              }}>Edit</button>}
              {' '}
              <button className={form.button} type="button" disabled={busy}
                onClick={() => void change('delete', entry, entry.value.revision)}>{entry.kind === 'grant' ? 'Remove grant' : 'Remove delegation'}</button>
            </li>
          )
        })}
      </ul>
    </section>
  )
}
