import { useState, type FormEvent } from 'react'
import { replacePolicy } from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

function isForbidden(err: unknown): boolean {
  return err instanceof Error && (err.message === 'forbidden' || err.message.includes('403'))
}

export function Admin() {
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const [policyJSON, setPolicyJSON] = useState('{"previous":0,"grants":[]}')
  const [policyRev, setPolicyRev] = useState<number | null>(null)

  function capture(err: unknown, fallback: string) {
    if (isForbidden(err)) {
      setError('Admin access required (403). Your account is not in the Center admins list.')
      return
    }
    setError(err instanceof Error ? err.message : fallback)
  }

  async function onReplacePolicy(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(null)
    setPolicyRev(null)
    try {
      const parsed = JSON.parse(policyJSON) as { previous?: number; grants?: unknown[] }
      if (typeof parsed.previous !== 'number' || !Array.isArray(parsed.grants)) {
        throw new Error('policy JSON needs previous (number) and grants (array)')
      }
      const res = await replacePolicy(parsed.previous, parsed.grants)
      setPolicyRev(res.revision)
    } catch (err: unknown) {
      capture(err, 'policy failed')
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Admin</h1>
      <p className={styles.lead}>
        Operator controls for Executor/Worker enrollment and policy. Requires a Center admin subject.
      </p>
      {error ? <p className={chatStyles.error}>{error}</p> : null}

      <p><a href="/v1/admin/enrollment">Manage node enrollment and encryption keys</a></p>

      <h2 className={chatStyles.cardTitle}>Replace policy</h2>
      <form className={chatStyles.form} onSubmit={(e) => void onReplacePolicy(e)}>
        <label className={chatStyles.label}>
          Policy JSON
          <textarea
            className={chatStyles.input}
            rows={8}
            value={policyJSON}
            onChange={(e) => setPolicyJSON(e.target.value)}
            disabled={busy}
          />
        </label>
        <button className={chatStyles.button} type="submit" disabled={busy}>
          Replace policy
        </button>
      </form>
      {policyRev != null ? <p className={styles.lead}>Revision {policyRev}</p> : null}
    </section>
  )
}
