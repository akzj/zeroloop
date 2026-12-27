import { useEffect, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { getJob, listJobs, type Job } from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

export function Jobs() {
  const [jobs, setJobs] = useState<Job[]>([])
  const [filters, setFilters] = useState<Record<string, string>>({})
  const [cursors, setCursors] = useState<(string | undefined)[]>([undefined])
  const [next, setNext] = useState<string>()
  const [loading, setLoading] = useState(true)
  const detailRequest = useRef<AbortController | null>(null)
  const [selected, setSelected] = useState<Job | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    void listJobs(filters, cursors.at(-1), controller.signal)
      .then(page => {
        if (controller.signal.aborted) return
        setJobs(page.jobs ?? [])
        setNext(page.next)
        setError(null)
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) setError(err instanceof Error ? err.message : 'Could not load jobs.')
      })
      .finally(() => { if (!controller.signal.aborted) setLoading(false) })
    return () => {
      controller.abort()
      detailRequest.current?.abort()
    }
  }, [filters, cursors])

  function resetPage() {
    detailRequest.current?.abort()
    setSelected(null)
    setJobs([])
    setNext(undefined)
    setError(null)
    setLoading(true)
  }

  async function openJob(id: string) {
    detailRequest.current?.abort()
    const controller = new AbortController()
    detailRequest.current = controller
    setSelected(null)
    setError(null)
    try {
      const job = await getJob(id, controller.signal)
      if (!controller.signal.aborted) setSelected(job)
    } catch (err: unknown) {
      if (!controller.signal.aborted) setError(err instanceof Error ? err.message : 'load job failed')
    }
  }

  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Jobs</h1>
      <p className={styles.lead}>Read-only view of Executor jobs owned by your account.</p>
      {error ? <p className={chatStyles.error}>{error}</p> : null}

      <form className={chatStyles.form} onSubmit={event => {
        event.preventDefault()
        const data = new FormData(event.currentTarget)
        setFilters(Object.fromEntries([...data].map(([key, value]) => [key, String(value).trim()]).filter(([, value]) => value)))
        resetPage()
        setCursors([undefined])
      }}>
        <label className={chatStyles.label}>Workspace<input className={chatStyles.input} name="workspace_id" /></label>
        <label className={chatStyles.label}>Agent<input className={chatStyles.input} name="agent_id" /></label>
        <label className={chatStyles.label}>Executor<input className={chatStyles.input} name="executor_id" /></label>
        <button className={chatStyles.button} type="submit" disabled={loading}>Filter jobs</button>
      </form>

      {loading || error && jobs.length === 0 ? null : jobs.length === 0 ? (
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
                {job.state} · executor {job.spec.executor_id}{job.executor_environment && ` · ${job.executor_environment}`} · {job.spec.content_ref}
              </p>
            </li>
          ))}
        </ul>
      )}

      <div className={chatStyles.form}>
        <button className={chatStyles.button} type="button" disabled={loading || cursors.length === 1} onClick={() => {
          resetPage()
          setCursors(current => current.slice(0, -1))
        }}>Previous page</button>
        <button className={chatStyles.button} type="button" disabled={loading || !next} onClick={() => {
          resetPage()
          setCursors(current => [...current, next])
        }}>Next page</button>
      </div>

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
              <dd>{selected.spec.executor_id}{selected.executor_environment && ` · ${selected.executor_environment}`}</dd>
            </div>
            <div>
              <dt>Content ref</dt>
              <dd>{selected.spec.content_ref}</dd>
            </div>
            <JobResult state={selected.state} result={selected.result} />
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

export function JobResult({ state, result }: Pick<Job, 'state' | 'result'>) {
  if (state !== 'finished') return null
  return (
    <>
      <div>
        <dt>Exit</dt>
        <dd>{result.exit_code}</dd>
      </div>
      {result.logs_ref ? (
        <div>
          <dt>Logs</dt>
          <dd>{result.logs_ref}</dd>
        </div>
      ) : null}
    </>
  )
}
