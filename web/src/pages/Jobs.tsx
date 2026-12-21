import { useEffect, useState } from 'react'
import { Link } from 'react-router-dom'
import { getJob, listJobs, type Job } from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

export function Jobs() {
  const [jobs, setJobs] = useState<Job[]>([])
  const [selected, setSelected] = useState<Job | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    let cancelled = false
    void listJobs()
      .then((next) => {
        if (!cancelled) {
          setJobs(next)
          setError(null)
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) setError(err instanceof Error ? err.message : 'load failed')
      })
    return () => {
      cancelled = true
    }
  }, [])

  async function openJob(id: string) {
    setError(null)
    try {
      setSelected(await getJob(id))
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'load job failed')
    }
  }

  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Jobs</h1>
      <p className={styles.lead}>Read-only view of Executor jobs owned by your account.</p>
      {error ? <p className={chatStyles.error}>{error}</p> : null}

      {jobs.length === 0 ? (
        <p className={styles.lead}>No jobs yet.</p>
      ) : (
        <ul className={chatStyles.list}>
          {jobs.map((job) => (
            <li key={job.spec.id} className={chatStyles.card}>
              <div className={chatStyles.cardTitle}>
                <button type="button" className={chatStyles.link} onClick={() => void openJob(job.spec.id)}>
                  {job.spec.id}
                </button>
              </div>
              <p className={styles.lead}>
                {job.state} · executor {job.spec.executor_id} · {job.spec.content_ref}
              </p>
            </li>
          ))}
        </ul>
      )}

      {selected ? (
        <div className={chatStyles.card}>
          <div className={chatStyles.cardTitle}>{selected.spec.id}</div>
          <dl className={styles.meta}>
            <div>
              <dt>State</dt>
              <dd>{selected.state}</dd>
            </div>
            <div>
              <dt>Executor</dt>
              <dd>{selected.spec.executor_id}</dd>
            </div>
            <div>
              <dt>Content ref</dt>
              <dd>{selected.spec.content_ref}</dd>
            </div>
            <div>
              <dt>Exit</dt>
              <dd>{selected.result.exit_code}</dd>
            </div>
            {selected.result.logs_ref ? (
              <div>
                <dt>Logs</dt>
                <dd>{selected.result.logs_ref}</dd>
              </div>
            ) : null}
          </dl>
          <p className={styles.lead}>
            <Link className={chatStyles.link} to="/app/workspaces">
              Back to workspaces
            </Link>
          </p>
        </div>
      ) : null}
    </section>
  )
}
