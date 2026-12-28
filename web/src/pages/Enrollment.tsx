import { useEffect, useState, type FormEvent } from 'react'
import { Link } from 'react-router-dom'
import { changeEnrollment, enrollmentState, type EnrollmentAction, type EnrollmentState, type JoinRequest } from '../api'
import css from './Admin.module.css'
import styles from './Page.module.css'

function errorText(err: unknown) {
  return err instanceof Error ? err.message : 'Enrollment unavailable.'
}

export function Enrollment() {
  const [state, setState] = useState<EnrollmentState>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [offline, setOffline] = useState('')
  const [notice, setNotice] = useState('')
  const [invite, setInvite] = useState<EnrollmentState['Invite']>()
  useEffect(() => {
    if (busy) return
    const controller = new AbortController()
    const { signal } = controller
    let timer: number | undefined
    async function refresh() {
      try {
        const result = await enrollmentState(signal)
        if (!signal.aborted) { setState(result); setOffline('') }
      } catch (err) {
        if (!signal.aborted) setOffline(errorText(err))
      } finally {
        if (!signal.aborted) timer = window.setTimeout(refresh, 4000)
      }
    }
    void refresh()
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [busy])

  async function submit(event: FormEvent<HTMLFormElement>, action: EnrollmentAction) {
    event.preventDefault()
    const form = event.currentTarget
    const fields = new URLSearchParams()
    new FormData(form).forEach((value, key) => fields.set(key, String(value)))
    if (action === '/revoke' && !window.confirm(`Revoke ${fields.get('role')} ${fields.get('node')}?`)) return
    setBusy(true); setError(''); setNotice(''); setInvite(undefined)
    try {
      const result = await changeEnrollment(action, fields)
      setState(result)
      if (result.Invite.ID) setInvite(result.Invite)
      setNotice(result.Message || (action === '/join/approve' ? 'Executor verified. Access has not been granted.' : ''))
      form.reset()
    } catch (err) { setError(errorText(err)) }
    finally { setBusy(false) }
  }
  const disabled = busy || !!offline || !state
  const requests = [...(state?.Joins ?? [])].sort((a, b) => b.Expires.localeCompare(a.Expires))
  return <section className={`${styles.page} ${css.admin}`}>
    <header className={css.bar}>
      <h1 className={styles.title}>Executor enrollment</h1>
      <Link to="/app/admin">← Executor access</Link>
    </header>
    {(offline || error) && <p role="alert">{offline || error}</p>}
    {notice && <p className={css.notice} role="status">{notice}</p>}
    {!state && !offline && <p role="status">Loading enrollment…</p>}
    {state && (state.JoinEnabled ? <>
      <form className={css.panel} onSubmit={e => void submit(e, '/join/create')}>
        <h2>Generate install command</h2>
        <div className={css.actions}>
          <label>Machine name <input name="name" placeholder="build-server" autoComplete="off" required maxLength={63} pattern="[a-z][a-z0-9\-]{0,62}" /></label>
          <button className={css.grant} disabled={disabled}>Generate command</button>
        </div>
        <p className={css.hint}>Use lowercase letters, digits and hyphens, starting with a letter. Links expire in 5 minutes.</p>
      </form>
      {requests.map(row => <Machine key={row.ID} row={row} disabled={disabled} approve={e => void submit(e, '/join/approve')} />)}
    </> : <p className={css.panel}>Install commands are disabled. Configure Join in Enrollment and restart the service.</p>)}
    {invite && <section className={css.panel}><h2>Manual invitation</h2><code>ID: {invite.ID}</code><code>Token: {invite.Token}</code><button onClick={() => setInvite(undefined)}>Dismiss</button></section>}
    <details className={css.panel}>
      <summary>Advanced · Manual invitations, revocation and public keys</summary>
      {(['/invite', '/revoke'] as const).map(action => <form key={action} className={css.advanced} onSubmit={e => void submit(e, action)}>
        <label>Role <select name="role"><option>executor</option><option>worker</option></select></label>
        <label>Node ID <input name="node" required /></label>
        {action === '/invite' && <label>Executor name <input name="name" /></label>}
        <button disabled={disabled}>{action === '/invite' ? 'Create invitation' : 'Revoke node'}</button>
      </form>)}
      <form className={css.advanced} onSubmit={e => void submit(e, '/output-key')}>
        <label>Key Service public key <input name="public_key" required placeholder="X25519 (base64)" /></label>
        <button disabled={disabled}>Publish key</button>
      </form>
    </details>
  </section>
}

export function Machine({ row, disabled, approve }: { row: JoinRequest; disabled: boolean; approve: (e: FormEvent<HTMLFormElement>) => void }) {
  const [copy, setCopy] = useState('Copy command')
  async function copyCommand() {
    try { await navigator.clipboard.writeText(row.Command); setCopy('Copied') }
    catch { setCopy('Select and copy manually') }
  }
  return <article className={css.panel}>
    <div className={css.bar}><h2>{row.Name}</h2><span className={css.hint}>{row.Node}</span></div>
    {row.Issued ? <p className={css.notice}>Verified · Certificate issued</p> : <>
      {row.Command && <>
        <div className={css.bar}><span>Run as a dedicated non-root user on the target machine</span><button onClick={() => void copyCommand()}>{copy}</button></div>
        <code className={css.command}>{row.Command}</code>
      </>}
      <p className={css.hint}>Expires {new Date(row.Expires).toLocaleTimeString()} · {row.Fingerprints?.length ? 'Compare the fingerprint with the target terminal before verifying.' : 'Waiting for machine…'}</p>
      {row.Fingerprints?.map(fp => <form key={fp} className={css.bar} onSubmit={approve}>
        <input type="hidden" name="id" value={row.ID} /><input type="hidden" name="fp" value={fp} />
        <code>{fp}</code><button disabled={disabled}>Verify fingerprint</button>
      </form>)}
    </>}
  </article>
}
