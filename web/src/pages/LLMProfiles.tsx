import { useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import styles from './Page.module.css'
import { api, type Login } from '../api'
import form from './Chat.module.css'
import { useProfiles, path, type Directory, type Profile, type Profiles } from './useProfiles'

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
      <Link to="/app/profile" onClick={onManage}>Add your first LLM profile</Link>
    )}
  </>
}

export function ProfilePage({ session }: { session: Login }) {
  const profiles = useProfiles()
  return (
    <section className={`${styles.page} ${styles.profile}`}>
      <header>
        <h1 className={styles.title}>My profile</h1>
        {session.Email?.trim() && <p className={styles.lead}>{session.Email.trim()}</p>}
      </header>
      <section id="llm-profiles" aria-label="My LLM profiles">
        <h2>My LLM profiles</h2>
        <ProfileSettings profiles={profiles} />
      </section>
      <Link className={styles.profileLink} to="/app/workspaces">Manage workspaces</Link>
    </section>
  )
}

export function ProfileSettings({ profiles }: { profiles: Profiles }) {
  const { data, setData } = profiles
  const [editing, setEditing] = useState<Profile>()
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  if (profiles.error) return <p role="alert">Could not load your LLM profiles. Reload the page to try again.</p>
  if (!data) return <p role="status">Loading profiles…</p>
  if (!data.enabled) return <p className={styles.lead}>
    Personal LLM profiles are disabled on this server. Ask your administrator to enable the model catalog.
  </p>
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
      setEditing(undefined)
      setNotice(`Saved ${id}.`)
    } catch { setNotice('Could not save profile. Check the name and key, then retry.') }
    finally { setBusy(false) }
  }
  return <>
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
  </>
}
