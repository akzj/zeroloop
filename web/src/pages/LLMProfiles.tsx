import { useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import styles from './Page.module.css'
import { api, type Login } from '../api'
import form from './Chat.module.css'
import { available, deleteProfile, deepSeekOptions, profileFields, useProfiles, path, type Directory, type Profile, type Profiles } from './useProfiles'

export function ProfileSelect({ profiles, busy, onManage }: { profiles: Profiles; busy?: boolean; onManage?: () => void }) {
  const { data, selected, select, error } = profiles
  if (error) return <p role="alert">Could not load your LLM profiles. Reload to retry.</p>
  if (!data) return <small>Loading LLM profiles…</small>
  if (!data.enabled) return null
  return <>
    <label className={form.label}>LLM profile
      <select className={form.input} value={selected} onChange={e => select(e.target.value)} disabled={busy} required>
        <option value="" disabled>Choose a profile…</option>
        {data.profiles.map(p => <option key={p.id} value={p.id} disabled={!available(data, p)}>
          {p.id} · {p.model}
        </option>)}
      </select>
    </label>
    {!data.profiles.some(p => available(data, p)) && (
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

const suffixes = { responses: '/responses', chat: '/chat/completions', messages: '/messages' }

function ProfileFields({ data, editing }: { data: Directory; editing?: Profile }) {
  const templates = data.templates ?? []
  const original = editing?.base_url ? editing : templates.find(t => t.model === (editing?.preset || editing?.model)) ?? templates[0]
  const [values, setValues] = useState(() => profileFields(original, editing?.model))
  const { model, base, wire, effort, windowSize, limit } = values
  const change = (patch: Partial<typeof values>) => setValues(old => ({ ...old, ...patch }))
  const chat = wire === 'chat'
  const efforts = wire === 'messages' ? ['off', 'low', 'high', 'max'] : ['low', 'medium', 'high', 'xhigh']
  const endpoint = base.trim().replace(/\/+$/, '')
  const [fill, setFill] = useState(0)
  function applyTemplate(t?: typeof original) {
    setValues(profileFields(t))
    setFill(n => n + 1)
  }
  const ds = values.deepseek
  const flash = ['deepseek-flash', 'deepseek-v4.1-flash'].includes(model.trim())
  const max = Number(windowSize) || 0
  return <>
    {!editing && templates.length > 0 && <div className={styles.quickFill}>
      <span>Quick fill</span>
      {templates.map(t => <button className={form.button} type="button" key={t.model}
        onClick={() => applyTemplate(t)}>{t.model}</button>)}
      <button type="button" className={form.button} onClick={() => applyTemplate()}>Clear settings</button>
    </div>}
    <label className={form.label}>Profile name
      <input className={form.input} name="profile" required defaultValue={editing?.id} readOnly={!!editing}
        pattern="[a-zA-Z0-9][a-zA-Z0-9_:.\-]{0,127}" placeholder="personal" />
    </label>
    <label className={form.label}>Model
      <input className={form.input} name="model" value={model} maxLength={256}
        autoComplete="off" spellCheck={false} required readOnly={!!editing} placeholder="Enter model ID"
        onChange={e => change({ model: e.target.value })} />
    </label>
    <label className={form.label}>Base URL
      <input className={form.input} type="url" name="base_url" value={base} maxLength={1024}
        placeholder="https://proxy.example.com/v1" autoComplete="off" spellCheck={false}
        required readOnly={!!editing} onChange={e => change({ base: e.target.value })} />
    </label>
    <label className={form.label}>API format
      <select className={form.input} name="wire_api" disabled={!!editing} value={wire}
        onChange={e => change({ wire: e.target.value as typeof wire, effort: '' })}>
        <option value="responses">OpenAI Responses</option>
        <option value="chat">OpenAI Chat Completions</option>
        <option value="messages">DeepSeek Messages</option>
      </select>
    </label>
    <label className={form.label}>Reasoning effort
      <select className={form.input} name="reasoning_effort" value={effort} disabled={!!editing}
        onChange={e => change({ effort: e.target.value })}>
        <option value="">{wire === 'messages' ? 'Default (high)' : 'Provider default'}</option>
        {efforts.map(e => <option key={e}>{e}</option>)}
      </select>
    </label>
    <label className={form.label}>Context window (tokens)
      <input className={form.input} name="context_window" type="number" min={0} max={Number.MAX_SAFE_INTEGER}
        value={windowSize} placeholder="Unspecified" readOnly={!!editing}
        onChange={e => change({ windowSize: e.target.value })} />
    </label>
    <label className={form.label}>Auto compact limit (tokens)
      <input className={form.input} name="auto_compact_limit" type="number" min={0}
        max={max ? max - 1 : Number.MAX_SAFE_INTEGER} disabled={chat} readOnly={!!editing}
        value={chat ? '' : limit} placeholder={chat ? 'Unavailable for Chat Completions' : '0 disables auto compaction'}
        onChange={e => change({ limit: e.target.value })} />
    </label>
    {wire === 'messages' && <fieldset key={fill} className={styles.deepseek} disabled={!!editing}>
      <legend>DeepSeek Messages</legend>
      <label className={form.label}>Image input
        <select className={form.input} name="image_input" defaultValue={String(ds?.image_input ?? '')}>
          <option value="">Auto ({flash ? 'on' : 'off'})</option>
          <option value="true">On</option><option value="false">Off</option>
        </select>
      </label>
      <label className={form.label}>Harness headers
        <select className={form.input} name="harness_headers" defaultValue={String(ds?.harness_headers ?? true)}>
          <option value="true">On (anonymous IDs)</option><option value="false">Off</option>
        </select>
      </label>
      <label className={form.label}>Max output tokens
        <input className={form.input} type="number" min={1} max={256000} name="max_tokens" defaultValue={ds?.max_tokens}
          placeholder={flash || model.trim() === 'deepseek-v4-pro' ? '256000' : '32768'} />
      </label>
      <label className={form.label}>Temperature
        <input className={form.input} type="number" min={0} max={2} step="any" name="temperature" defaultValue={ds?.temperature} placeholder="Provider default" />
      </label>
      <label className={form.label}>Stream idle timeout (ms)
        <input className={form.input} type="number" min={1} max={86400000} name="stream_idle_timeout_ms" defaultValue={ds?.stream_idle_timeout_ms} placeholder="300000" />
      </label>
      <label className={form.label}>Images per request
        <input className={form.input} type="number" min={1} max={600} name="max_images_per_request" defaultValue={ds?.max_images_per_request} placeholder="600" />
      </label>
      <label className={form.label}>Inline image budget (bytes)
        <input className={form.input} type="number" min={1} max={20971520} name="max_inline_request_image_bytes" defaultValue={ds?.max_inline_request_image_bytes} placeholder="20971520" />
      </label>
      <label className={form.label}>Stop sequences
        <textarea className={form.input} name="stop_sequences" rows={2} defaultValue={ds?.stop_sequences?.join('\n')} placeholder="One per line" />
      </label>
    </fieldset>}
    <label className={form.label}>API key
      <input key={wire + endpoint} className={form.input} name="key" type="password" autoComplete="new-password" maxLength={3072} required />
    </label>
    <small className={styles.endpointHint}>
      {chat && <>Chat Completions does not support automatic compaction. </>}
      {endpoint && <>Your API key and conversation will be sent to <code>{endpoint}{wire === 'messages' && endpoint.endsWith('/anthropic') ? '/v1' : ''}{suffixes[wire]}</code>.</>}
    </small>
  </>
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
  async function remove(p: Profile) {
    if (busy || !window.confirm(`Delete profile “${p.id}” and its saved API key? This cannot be undone.`)) return
    setBusy(true)
    setNotice('')
    try {
      setData(await deleteProfile(p.id))
      if (editing?.id === p.id) setEditing(undefined)
      setNotice(`Deleted ${p.id}.`)
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Could not delete profile.')
    } finally { setBusy(false) }
  }
  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (busy) return
    const node = e.currentTarget
    const values = new FormData(node)
    const id = editing?.id ?? String(values.get('profile')).trim()
    const model = editing?.model ?? String(values.get('model')).trim()
    const base = String(values.get('base_url') ?? '').trim().replace(/\/+$/, '')
    const wire = values.get('wire_api')
    const route = editing ?? {
      base_url: base, wire_api: wire, deepseek: deepSeekOptions(values), reasoning_effort: values.get('reasoning_effort'),
      context_window: Number(values.get('context_window')), auto_compact_limit: Number(values.get('auto_compact_limit')),
    }
    if (!editing && data?.profiles.some(p => p.id === id)) {
      setNotice('That name is in use. Choose Replace key to update it.')
      return
    }
    setBusy(true)
    setNotice('')
    try {
      const result = await api<Directory>(path, {
        method: 'PUT', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...route, id, model, api_key: values.get('key') }),
      })
      node.reset()
      setData(result)
      setEditing(undefined)
      setNotice(`Saved ${id}.`)
    } catch { setNotice('Could not save profile. Check the model ID, HTTPS URL, token limits and API key.') }
    finally { setBusy(false) }
  }
  return <>
    <p>Use your own API key across your workspaces. Replacing a key affects every agent using that profile.</p>
    {data.profiles.map(p => <div className={styles.profileRow} key={p.id}>
      <div><strong>{p.id}</strong><small>{p.model}{p.base_url && <> · {p.wire_api} · {p.base_url}</>}</small></div>
      {available(data, p) ? (
        <button className={form.button} type="button" disabled={busy} onClick={() => { setEditing(p); setNotice('') }}>Replace key</button>
      ) : <span>Unavailable</span>}
      <button type="button" className={styles.deleteProfile} disabled={busy} aria-label={`Delete ${p.id}`}
        onClick={() => void remove(p)}>Delete</button>
    </div>)}
    <p role="status">{notice}</p>
    <form key={editing ? 'edit-' + editing.id : 'new-' + data.profiles.length} className={styles.profileForm} onSubmit={e => void save(e)}>
      <ProfileFields data={data} editing={editing} />
      <div className={styles.profileActions}>
        <button className={form.button} disabled={busy}>{editing ? 'Replace key' : 'Add profile'}</button>
        {editing && <button type="button" className={form.button} disabled={busy} onClick={() => setEditing(undefined)}>Cancel</button>}
      </div>
    </form>
  </>
}
