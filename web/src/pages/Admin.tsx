import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { saveExecutorProfile, changeExecutionPolicy, getExecutionPolicy, type Login, type ExecutionPolicy, type PolicyEntry } from '../api'
import { useAccessDirectory } from './ExecutorDirectory'
import { accessOptions, userLabels } from './accessOptions'
import { AccessPicker } from './AccessPicker'
import css from './Admin.module.css'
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

export function Admin({ session }: { session: Login }) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 15000)
    return () => window.clearInterval(timer)
  }, [])
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(true)
  const [agent, setAgent] = useState('')
  const [executor, setExecutor] = useState('')
  const [recipient, setRecipient] = useState('')
  const [duration, setDuration] = useState('permanent')
  const [notice, setNotice] = useState('')
  const [saving, setSaving] = useState(false)
  const [cursors, setCursors] = useState([0])
  const [refresh, setRefresh] = useState(0)
  const { nodes, rows, unavailable } = useAccessDirectory(refresh)
  const { users, agents } = useMemo(() => accessOptions(rows ?? [], session, agent), [rows, session, agent])
  const user = users.find(u => u.key === recipient)?.user
  const machine = nodes?.find(node => node.id === executor)
  const filterUser = user ?? (agent ? users[0]?.user : undefined)
  const filters = useMemo(() => {
    const query: Record<string, string> = {}
    if (executor) query.executor_id = executor
    if (filterUser) { query.issuer = filterUser.Issuer; query.subject = filterUser.ID }
    return query
  }, [executor, filterUser])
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

  function resetPage() {
    setCursors([0])
    setError(null)
    setNotice('')
    setBusy(true)
    setPolicy(null)
  }

  function reload() {
    setBusy(true)
    setError(null)
    setRefresh(value => value + 1)
  }

  async function change(action: 'create' | 'update' | 'delete', entry: PolicyEntry, expected?: number) {
    setSaving(true)
    setNotice('')
    setError(null)
    try {
      await changeExecutionPolicy(action, entry, expected)
      setNotice(action === 'create' ? 'Access granted. The user can now enable this Executor for their Agents.' : 'Access rule removed.')
      setCursors([0])
      reload()
    } catch (err) {
      setError(policyError(err))
    } finally { setSaving(false) }
  }

  async function saveProfile(event: FormEvent<HTMLFormElement>, id: string, revision: number) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    setSaving(true)
    setNotice('')
    setError(null)
    try {
      await saveExecutorProfile(id, { revision, environment: String(data.get('environment')), purpose: String(data.get('purpose')) })
      reload()
    } catch (err) {
      setError(policyError(err))
    } finally { setSaving(false) }
  }

  function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    if (!user || !machine || unavailable || busy || saving || !policy || existing) return
    const end = duration === 'custom' ? Date.parse(String(data.get('end'))) :
      duration === 'permanent' ? undefined : Date.now() + Number(duration) * 60000
    if (end !== undefined && (!Number.isFinite(end) || end <= Date.now())) {
      setError('Choose a future expiry date.')
      return
    }
    void change('create', { kind: 'delegation', value: {
      user, executor_id: machine.id, workspace_id: '', operation: 'shell',
      expires_at: end ? new Date(end).toISOString() : undefined,
    } })
  }

  const existing = user && machine && policy?.delegations.some(d => !d.workspace_id &&
    d.user.ID === user.ID && d.user.Issuer === user.Issuer && d.executor_id === machine.id)
  const disabled = saving || !rows || !nodes || unavailable
  const machines = (nodes ?? []).map(n => ({ key: n.id, label: n.name || n.id, detail: (n.online ? 'Online' : 'Offline') + ' · ' + n.id }))
  const userLabel = userLabels(rows ?? [], session, policy?.user_emails)
  const entries: PolicyEntry[] = [
    ...(policy?.delegations.map(value => ({ kind: 'delegation' as const, value })) ?? []),
    ...(policy?.grants.map(value => ({ kind: 'grant' as const, value })) ?? []),
  ]

  return (
    <section className={styles.page + " " + css.admin}>
      <header className={css.bar}>
        <h1 className={styles.title}>Executor access</h1>
        <a href="/v1/admin/enrollment" target="_blank" rel="noopener noreferrer">Add or verify Executor ↗</a>
      </header>
      <form className={css.panel} onSubmit={save}>
        <div className={css.grid}>
          <AccessPicker label="Executor" placeholder="Select machine" options={machines} value={executor}
            disabled={disabled} onChange={key => { setExecutor(key); resetPage() }} />
          <AccessPicker label="Filter by Agent" placeholder="All Agents" options={agents} value={agent}
            disabled={disabled} onChange={key => { setAgent(key); setRecipient(''); resetPage() }} />
          <AccessPicker label="User" placeholder="Search by email" options={users} value={recipient}
            disabled={disabled} onChange={key => { setRecipient(key); resetPage() }} />
        </div>
        <p className={css.hint}>Filter by Agent to find its owner. The user can enable Shell access for any Agent they own.</p>
        <div className={css.bar}>
          <div className={css.actions}>
            <select aria-label="Access duration" value={duration} disabled={saving} onChange={e => setDuration(e.target.value)}>
              <option value="permanent">Permanent</option>
              <option value="30">30 minutes</option>
              <option value="60">1 hour</option>
              <option value="1440">1 day</option>
              <option value="custom">Custom expiry</option>
            </select>
            {duration === 'custom' && <input aria-label="Expires (local time)" type="datetime-local" name="end" required />}
            {machine && <span className={css.status} data-online={machine.online}>{machine.online ? 'Online' : 'Offline'} · {machine.id}</span>}
          </div>
          <button className={css.grant} disabled={disabled || busy || !policy || !machine || !user || existing}>
            {existing ? 'Rule exists' : 'Grant access'}
          </button>
        </div>
        {unavailable ? <p role="alert" className={form.error}>Directory unavailable. Refresh to retry.</p> :
          !rows || !nodes ? <p role="status">Loading directory…</p> :
          !nodes.length && <p>No registered Executors yet.</p>}
        {notice && <p role="status" className={css.notice}>{notice}</p>}
      </form>
      {error && <p className={form.error} role="alert">{error}</p>}
      <div className={css.bar}>
        <h2>Access rules</h2>
        <div className={css.actions}>
          {(agent || recipient || executor) && <button type="button" disabled={saving} onClick={() => {
            setExecutor(''); setAgent(''); setRecipient(''); resetPage()
          }}>Clear filters</button>}
          <button type="button" disabled={busy || saving} onClick={reload}>Refresh</button>
        </div>
      </div>
      {busy && <p role="status" className={css.hint}>Loading rules…</p>}
      {!busy && policy && entries.length === 0 && <p className={css.hint}>No matching rules.</p>}
      <ul className={css.rules}>
        {entries.map(entry => {
          const s = entryScope(entry)
          const archived = entry.kind === 'grant' || !!s.workspace_id
          const end = entry.kind === 'delegation' ? entry.value.expires_at : undefined
          const expired = end && Date.parse(end) <= now
          return (
            <li key={JSON.stringify([entry.kind, s])}>
              <p><strong>{s.executor_id}</strong> · {userLabel(s.user)}<br />
                {archived ? `Archived · inactive · ${s.workspace_id} ${s.agent_id}` : end
                  ? `${expired ? 'Expired' : 'Expires'} ${new Date(end).toLocaleString()}` : 'Permanent'}
              </p>
              <button className={form.button} type="button" disabled={busy || saving} onClick={() => {
                if (!window.confirm(archived ? 'Delete this inactive rule?' : `Revoke ${s.executor_id} from ${userLabel(s.user)} across all Workspaces? All Agent grants and queued jobs for this machine will be cancelled.`)) return
                void change('delete', entry, entry.value.revision)
              }}>{archived || expired ? 'Remove rule' : 'Revoke user access'}</button>
            </li>
          )
        })}
      </ul>
      {(cursors.length > 1 || !!policy?.next) && <div className={css.actions}>
        <button disabled={busy || saving || cursors.length === 1} onClick={() => {
          setBusy(true); setCursors(current => current.slice(0, -1))
        }}>Previous</button>
        <button disabled={busy || saving || !policy?.next} onClick={() => {
          const next = policy?.next
          if (next) { setBusy(true); setCursors(current => [...current, next]) }
        }}>Next</button>
      </div>}
      {policy?.profiles && Object.keys(policy.profiles).length > 0 && <details>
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
            <button className={form.button} disabled={busy || saving}>Save profile</button>
          </form>
        ))}
      </details>}
    </section>
  )
}
