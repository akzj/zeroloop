import { useState, type FormEvent } from 'react'
import { createWorker, type WorkerCredentials } from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

export function Admin() {
  const [id, setId] = useState('worker-a')
  const [error, setError] = useState<string | null>(null)
  const [creds, setCreds] = useState<WorkerCredentials | null>(null)
  const [busy, setBusy] = useState(false)

  async function onCreate(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(null)
    setCreds(null)
    try {
      setCreds(await createWorker(id.trim()))
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'create failed')
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Admin</h1>
      <p className={styles.lead}>
        Provision a Worker leaf for the Center Worker listener. Save the PEMs once; they are not stored
        again. Enrollment CA must match the Worker listener trust (typical local config uses one CA).
      </p>
      {error ? <p className={chatStyles.error}>{error}</p> : null}

      <form className={chatStyles.form} onSubmit={(e) => void onCreate(e)}>
        <label className={chatStyles.label}>
          Worker id
          <input
            className={chatStyles.input}
            value={id}
            onChange={(e) => setId(e.target.value)}
            required
            pattern="[A-Za-z0-9][A-Za-z0-9_-]{0,127}"
            disabled={busy}
          />
        </label>
        <button className={chatStyles.button} type="submit" disabled={busy}>
          Issue worker
        </button>
      </form>

      {creds ? (
        <div className={chatStyles.card}>
          <div className={chatStyles.cardTitle}>{creds.id}</div>
          <p className={styles.lead}>
            Write these to files and run:{' '}
            <code>
              zeroloop-worker -url https://CENTER_WORKER -cert worker.pem -key worker-key.pem -ca
              center-ca.pem -config worker.json
            </code>
          </p>
          <label className={chatStyles.label}>
            certificate_pem
            <textarea className={chatStyles.input} rows={8} readOnly value={creds.certificate_pem} />
          </label>
          <label className={chatStyles.label}>
            key_pem
            <textarea className={chatStyles.input} rows={8} readOnly value={creds.key_pem} />
          </label>
        </div>
      ) : null}
    </section>
  )
}
