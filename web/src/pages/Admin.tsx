import { useEffect, useState, type FormEvent } from 'react'
import { saveExecutorProfile, changeExecutionPolicy, getExecutionPolicy, type ExecutionPolicy, type PolicyEntry } from '../api'
import styles from './Page.module.css'
import form from './Chat.module.css'

function entryScope(entry: PolicyEntry) {
  if (entry.kind === 'delegation') return { ...entry.value, agent_id: '' }
  const r = entry.value.request
  return { user: r.User, workspace_id: r.WorkspaceID, agent_id: r.AgentID, executor_id: r.ExecutorID, operation: r.Operation }
}

function policyError(err: unknown): string {
  return err instanceof Error ? err.message : 'Could not manage execution policy.'
}

export function Admin() {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 15000)
    return () => window.clearInterval(timer)
  }, [])
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(true)
  const [filters, setFilters] = useState<Record<string, string>>({})
  const [cursors, setCursors] = useState([0])
  const [refresh, setRefresh] = useState(0)
  const [policy, setPolicy] = useState<ExecutionPolicy | null>(null)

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
    const data = new FormData(event.currentTarget)
    const read = (key: string) => String(data.get(key) ?? '').trim()
    const end = read('end')
    if (end && Date.parse(end) <= Date.now()) {
      setError('Choose a future expiry date.')
      return
    }
    void change('create', { kind: 'delegation', value: {
      user: { Issuer: read('issuer'), ID: read('subject') }, executor_id: read('executor'),
      workspace_id: '', operation: 'shell', expires_at: end ? new Date(end).toISOString() : undefined,
    } })
  }

  const entries: PolicyEntry[] = [
    ...(policy?.delegations.map(value => ({ kind: 'delegation' as const, value })) ?? []),
    ...(policy?.grants.map(value => ({ kind: 'grant' as const, value })) ?? []),
  ]

  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Admin</h1>
      <p><a href="/v1/admin/enrollment">Manage node enrollment and encryption keys</a></p>
      <h2 className={form.cardTitle}>Executor access for users</h2>
      <p>Users can authorize individual Agents in any Workspace they own. No Agent gets automatic access.</p>
      {error && <p className={form.error} role="alert">{error}</p>}
      {policy && <form className={form.form} onSubmit={save} key={policy.revision}>
        <label className={form.label}>OIDC issuer<input className={form.input} name="issuer" required maxLength={2048} /></label>
        <label className={form.label}>Subject ID<input className={form.input} name="subject" required maxLength={255} /></label>
        <label className={form.label}>Executor ID<input className={form.input} name="executor" required maxLength={128} /></label>
        <label className={form.label}>Expires (local time, blank for permanent)<input className={form.input} name="end" type="datetime-local" /></label>
        <button className={form.button} type="submit" disabled={busy}>Grant user access</button>
      </form>}
      <p><button className={form.button} type="button" disabled={busy} onClick={reload}>Refresh rules</button></p>
      <form className={form.form} onSubmit={event => {
        event.preventDefault()
        const data = new FormData(event.currentTarget)
        setFilters(Object.fromEntries([...data].map(([key, value]) => [key, String(value).trim()]).filter(([, value]) => value)))
        setBusy(true)
        setError(null)
        setCursors([0])
      }}>
        <label className={form.label}>Issuer<input className={form.input} name="issuer" /></label>
        <label className={form.label}>Subject ID<input className={form.input} name="subject" /></label>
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
          const archived = entry.kind === 'grant' || !!s.workspace_id
          const end = entry.kind === 'delegation' ? entry.value.expires_at : undefined
          const expired = end && Date.parse(end) <= now
          return (
            <li key={JSON.stringify([entry.kind, s])}>
              <p><strong>{s.executor_id}</strong> · {s.user.ID} ({s.user.Issuer})<br />
                {archived ? `Archived · inactive · ${s.workspace_id} ${s.agent_id}` : end
                  ? `${expired ? 'Expired' : 'Expires'} ${new Date(end).toLocaleString()}` : 'Permanent'}
              </p>
              <button className={form.button} type="button" disabled={busy} onClick={() => {
                if (!window.confirm(archived ? 'Delete this inactive rule?' : `Revoke ${s.executor_id} from ${s.user.ID} across all Workspaces? All Agent grants and queued jobs for this machine will be cancelled.`)) return
                void change('delete', entry, entry.value.revision)
              }}>{archived || expired ? 'Remove rule' : 'Revoke user access'}</button>
            </li>
          )
        })}
      </ul>
    </section>
  )
}
