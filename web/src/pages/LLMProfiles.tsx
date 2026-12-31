import { useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import { api } from '../api'
import form from './Chat.module.css'
import { path, type Directory, type Profile, type Profiles } from './useProfiles'

export function ProfileSelect({ profiles, busy, onManage }: { profiles: Profiles; busy?: boolean; onManage?: () => void }) {
  const { data, selected, select, error } = profiles
  if (error) return <p role="alert">Could not load your LLM profiles. Reload to retry.</p>
  if (!data) return <small>Loading LLM profiles…</small>
  if (!data.enabled) return null
  return <>
    <label className={form.label}>LLM profile
      <select className={form.input} value={selected} onChange={e => select(e.target.value)} disabled={busy} required>
        <option value="" disabled>Choose a profile…</option>
        {data.profiles.map(p => <option key={p.id} value={p.id} disabled={!data.models.includes(p.model)}>
          {p.id} · {p.model}
        </option>)}
      </select>
    </label>
    {!data.profiles.some(p => data.models.includes(p.model)) && (
      <Link to="/app/workspaces#llm-profiles" onClick={onManage}>Add your first LLM profile</Link>
    )}
  </>
}

export function ProfileSettings({ profiles }: { profiles: Profiles }) {
  const { data, setData, select } = profiles
  const [editing, setEditing] = useState<Profile>()
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  if (!data?.enabled) return null
  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (busy) return
    const node = e.currentTarget
    const values = new FormData(node)
    const id = editing?.id ?? String(values.get('profile')).trim()
    const model = editing?.model ?? values.get('model')
    if (!editing && data?.profiles.some(p => p.id === id)) {
      setNotice('That name is in use. Choose Replace key to update it.')
      return
    }
    setBusy(true)
    setNotice('')
    try {
      const result = await api<Directory>(path, {
        method: 'PUT', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id, model, api_key: values.get('key') }),
      })
      node.reset()
      setData(result)
      select(id)
      setEditing(undefined)
      setNotice(`Saved ${id}.`)
    } catch { setNotice('Could not save profile. Check the name and key, then retry.') }
    finally { setBusy(false) }
  }
  return <section id="llm-profiles" aria-label="My LLM profiles">
    <h2>My LLM profiles</h2>
    <p>Use your own API key across your workspaces. Replacing a key affects every agent using that profile.</p>
    {data.profiles.map(p => <p key={p.id}><strong>{p.id}</strong> · {p.model}{' '}
      {data.models.includes(p.model) ? (
        <button type="button" disabled={busy} onClick={() => { setEditing(p); setNotice('') }}>Replace key</button>
      ) : <span>Unavailable</span>}</p>)}
    <form key={editing?.id ?? ''} className={form.form} onSubmit={e => void save(e)}>
      <label className={form.label}>Profile name
        <input className={form.input} name="profile" required defaultValue={editing?.id} readOnly={!!editing}
          pattern="[a-zA-Z0-9][a-zA-Z0-9_:.\-]{0,127}" placeholder="personal" />
      </label>
      <label className={form.label}>Model
        <select className={form.input} name="model" defaultValue={editing?.model} disabled={!!editing} required>
          {data.models.map(m => <option key={m}>{m}</option>)}
        </select>
      </label>
      <label className={form.label}>API key
        <input className={form.input} name="key" type="password" autoComplete="new-password" maxLength={3072} required />
      </label>
      <button className={form.button} disabled={busy}>{editing ? 'Replace key' : 'Add profile'}</button>
      {editing && <button type="button" disabled={busy} onClick={() => setEditing(undefined)}>Cancel</button>}
    </form>
    <p role="status">{notice}</p>
  </section>
}
