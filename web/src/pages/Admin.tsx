import { useCallback, useEffect, useState, type FormEvent } from 'react'
import {
  approveKeysvc,
  createExecutorInvite,
  createWorker,
  createWorkerInvite,
  listKeysvcPending,
  replacePolicy,
  type InviteCredentials,
  type KeysvcPending,
  type KeysvcRelease,
  type WorkerCredentials,
} from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

function isForbidden(err: unknown): boolean {
  return err instanceof Error && (err.message === 'forbidden' || err.message.includes('403'))
}

export function Admin() {
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  const [workerId, setWorkerId] = useState('worker-a')
  const [creds, setCreds] = useState<WorkerCredentials | null>(null)

  const [execId, setExecId] = useState('executor-a')
  const [execName, setExecName] = useState('local')
  const [execInvite, setExecInvite] = useState<InviteCredentials | null>(null)

  const [inviteWorkerId, setInviteWorkerId] = useState('worker-b')
  const [workerInvite, setWorkerInvite] = useState<InviteCredentials | null>(null)

  const [policyJSON, setPolicyJSON] = useState('{"previous":0,"grants":[]}')
  const [policyRev, setPolicyRev] = useState<number | null>(null)

  const [pending, setPending] = useState<KeysvcPending[]>([])
  const [release, setRelease] = useState<KeysvcRelease | null>(null)

  function capture(err: unknown, fallback: string) {
    if (isForbidden(err)) {
      setError('Admin access required (403). Your account is not in the Center admins list.')
      return
    }
    setError(err instanceof Error ? err.message : fallback)
  }

  const refreshPending = useCallback(async () => {
    setPending(await listKeysvcPending())
  }, [])

  useEffect(() => {
    let cancelled = false
    void listKeysvcPending()
      .then((rows) => {
        if (!cancelled) setPending(rows)
      })
      .catch((err: unknown) => {
        if (!cancelled) capture(err, 'load key queue failed')
      })
    return () => {
      cancelled = true
    }
  }, [])

  async function onApprove(ticketId: string) {
    setBusy(true)
    setError(null)
    setRelease(null)
    try {
      setRelease(await approveKeysvc(ticketId))
      await refreshPending()
    } catch (err: unknown) {
      capture(err, 'approve failed')
    } finally {
      setBusy(false)
    }
  }

  async function onCreateWorker(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(null)
    setCreds(null)
    try {
      setCreds(await createWorker(workerId.trim()))
    } catch (err: unknown) {
      capture(err, 'create failed')
    } finally {
      setBusy(false)
    }
  }

  async function onExecutorInvite(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(null)
    setExecInvite(null)
    try {
      setExecInvite(await createExecutorInvite(execId.trim(), execName.trim(), 300))
    } catch (err: unknown) {
      capture(err, 'invite failed')
    } finally {
      setBusy(false)
    }
  }

  async function onWorkerInvite(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(null)
    setWorkerInvite(null)
    try {
      setWorkerInvite(await createWorkerInvite(inviteWorkerId.trim(), 300))
    } catch (err: unknown) {
      capture(err, 'invite failed')
    } finally {
      setBusy(false)
    }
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

      <h2 className={chatStyles.cardTitle}>Log key approvals</h2>
      <p className={styles.lead}>
        Pending unwrap tickets for sealed Executor logs. Approval returns a wrapped key only — never plaintext.
      </p>
      {pending.length === 0 ? (
        <p className={styles.lead}>No pending tickets.</p>
      ) : (
        <ul className={chatStyles.list}>
          {pending.map((row) => (
            <li key={row.ticket_id} className={chatStyles.card}>
              <div className={chatStyles.cardTitle}>{row.ticket_id}</div>
              <p className={styles.lead}>
                job {row.job_id} · node {row.node_id} · actor {row.actor}
                {row.logs_ref ? ` · logs ${row.logs_ref}` : ''}
              </p>
              <p className={styles.lead}>
                recipient <code>{row.recipient_fp.slice(0, 16)}…</code>
              </p>
              <button
                className={chatStyles.button}
                type="button"
                disabled={busy}
                onClick={() => void onApprove(row.ticket_id)}
              >
                Approve
              </button>
            </li>
          ))}
        </ul>
      )}
      {release ? (
        <div className={chatStyles.card}>
          <div className={chatStyles.cardTitle}>Release {release.ticket_id}</div>
          <p className={styles.lead}>
            Approved by {release.approved_by}
            {release.logs_ref ? ` · ${release.logs_ref}` : ''}
          </p>
          <label className={chatStyles.label}>
            wrapped_key (base64 JSON field)
            <textarea className={chatStyles.input} rows={3} readOnly value={release.wrapped_key} />
          </label>
        </div>
      ) : null}

      <h2 className={chatStyles.cardTitle}>Issue worker (dev)</h2>
      <form className={chatStyles.form} onSubmit={(e) => void onCreateWorker(e)}>
        <label className={chatStyles.label}>
          Worker id
          <input
            className={chatStyles.input}
            value={workerId}
            onChange={(e) => setWorkerId(e.target.value)}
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
            Dev one-shot PEMs. Prefer Worker invite + <code>zeroloop-worker redeem</code> for formal enrollment.
          </p>
          <label className={chatStyles.label}>
            certificate_pem
            <textarea className={chatStyles.input} rows={6} readOnly value={creds.certificate_pem} />
          </label>
          <label className={chatStyles.label}>
            key_pem
            <textarea className={chatStyles.input} rows={6} readOnly value={creds.key_pem} />
          </label>
          <label className={chatStyles.label}>
            sign_key_pem
            <textarea className={chatStyles.input} rows={6} readOnly value={creds.sign_key_pem} />
          </label>
        </div>
      ) : null}

      <h2 className={chatStyles.cardTitle}>Executor invite</h2>
      <form className={chatStyles.form} onSubmit={(e) => void onExecutorInvite(e)}>
        <label className={chatStyles.label}>
          Executor id
          <input className={chatStyles.input} value={execId} onChange={(e) => setExecId(e.target.value)} required disabled={busy} />
        </label>
        <label className={chatStyles.label}>
          Name
          <input className={chatStyles.input} value={execName} onChange={(e) => setExecName(e.target.value)} required disabled={busy} />
        </label>
        <button className={chatStyles.button} type="submit" disabled={busy}>
          Create invite
        </button>
      </form>
      {execInvite ? (
        <div className={chatStyles.card}>
          <p className={styles.lead}>
            ID: <code>{execInvite.ID}</code>
          </p>
          <label className={chatStyles.label}>
            Token
            <textarea className={chatStyles.input} rows={2} readOnly value={execInvite.Token} />
          </label>
        </div>
      ) : null}

      <h2 className={chatStyles.cardTitle}>Worker invite</h2>
      <form className={chatStyles.form} onSubmit={(e) => void onWorkerInvite(e)}>
        <label className={chatStyles.label}>
          Worker id
          <input
            className={chatStyles.input}
            value={inviteWorkerId}
            onChange={(e) => setInviteWorkerId(e.target.value)}
            required
            pattern="[A-Za-z0-9][A-Za-z0-9_-]{0,127}"
            disabled={busy}
          />
        </label>
        <button className={chatStyles.button} type="submit" disabled={busy}>
          Create invite
        </button>
      </form>
      {workerInvite ? (
        <div className={chatStyles.card}>
          <p className={styles.lead}>
            ID: <code>{workerInvite.ID}</code>
          </p>
          <label className={chatStyles.label}>
            Token
            <textarea className={chatStyles.input} rows={2} readOnly value={workerInvite.Token} />
          </label>
        </div>
      ) : null}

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
