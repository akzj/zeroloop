import { useContext, useEffect, useState } from 'react'
import { cancelJob, getOwnerJobDetails, listOpenJobs, type OwnerJob, type ToolCall } from '../api'
import { jobIntent, jobProgress } from './toolCallProgress'
import styles from './JobControls.module.css'

import { JobReadOnly } from './catalog'

type Scope = { workspace: string; agent: string }

export function CancelJob({ workspace, agent, id, state, requested }: Scope & {
  id: string; state?: string; requested?: boolean
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState(false)
  const [reply, setReply] = useState<OwnerJob>()
  if (useContext(JobReadOnly) || !jobProgress(state, requested)?.active) return null
  if (requested || reply) return <span role="status">{reply ? jobProgress(reply.state, reply.cancel_requested, reply.cancelled)?.state : 'Cancelling'}</span>
  async function cancel() {
    setBusy(true)
    setError(false)
    try { setReply(await cancelJob(workspace, agent, id)) }
    catch { setError(true) }
    finally {
      setBusy(false)
      window.dispatchEvent(new Event('jobs-refresh'))
    }
  }
  return <>
    <button className={styles.cancel} type="button" disabled={busy} onClick={() => void cancel()}>{busy ? 'Requesting…' : 'Cancel job'}</button>
    {error && <span role="alert">Cancellation unconfirmed. Check status.</span>}
  </>
}

function JobRow({ workspace, agent, job, intent }: Scope & { job: OwnerJob; intent?: string }) {
  const [view, setView] = useState(false)
  const [url, setURL] = useState<string>()
  useEffect(() => {
    if (!view) return
    const controller = new AbortController()
    void getOwnerJobDetails(workspace, agent, job.id, controller.signal).then(details => {
      if (!controller.signal.aborted) setURL(details.preview_viewer_url ?? '')
    }).catch(() => { if (!controller.signal.aborted) setURL('') })
    return () => controller.abort()
  }, [view, workspace, agent, job.id, job.output_bytes, job.state])
  return <div className={styles.row}>
    <span title={job.id}>{intent || job.id} · {job.executor_id} · {job.output_bytes} B</span>
    {!job.cancel_requested || job.state === 'result_unknown' ? jobProgress(job.state)?.state : null}
    <button type="button" aria-expanded={view} onClick={() => setView(!view)}>{view ? 'Hide' : 'View'}</button>
    <CancelJob workspace={workspace} agent={agent} id={job.id} state={job.state} requested={job.cancel_requested}/>
    {view && (url ? <iframe key={job.output_bytes} title="Job input and output" src={url} referrerPolicy="no-referrer"
      sandbox="allow-same-origin allow-popups allow-popups-to-escape-sandbox"/> : <p>{url === '' ? 'Content unavailable.' : 'Loading…'}</p>)}
  </div>
}

export function AgentJobs({ workspace, agent, calls }: Scope & { calls: ToolCall[] }) {
  const [page, setPage] = useState<{ jobs: OwnerJob[]; next: string }>()
  const [after, setAfter] = useState('')
  const [error, setError] = useState(false)
  useEffect(() => {
    let current: AbortController | undefined
    function refresh() {
      if (document.hidden) return
      current?.abort()
      current = new AbortController()
      const { signal } = current
      void listOpenJobs(workspace, agent, after, signal).then(result => {
        if (signal.aborted) return
        setPage(result)
        setError(false)
      }).catch(() => { if (!signal.aborted) setError(true) })
    }
    refresh()
    const timer = window.setInterval(refresh, 5000)
    window.addEventListener('jobs-refresh', refresh)
    window.addEventListener('online', refresh)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      current?.abort()
      window.clearInterval(timer)
      window.removeEventListener('jobs-refresh', refresh)
      window.removeEventListener('online', refresh)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [workspace, agent, after])
  return <section aria-label="Agent jobs" className={styles.panel}>
    {error && <p role="alert">Job status unavailable. Displayed data may be stale.</p>}
    {!page && !error && 'Loading jobs…'}
    {page && !page.jobs.length && (after ? 'No more jobs.' : 'No active or unresolved jobs.')}
    {[false, true].map(unknown => {
      const jobs = page?.jobs.filter(j => (j.state === 'result_unknown') === unknown)
      return jobs?.length ? <section key={String(unknown)}>
        <strong>{unknown ? 'Unknown results' : 'Active jobs'} ({jobs.length})</strong>
        {jobs.map(job => <JobRow key={job.id} workspace={workspace} agent={agent} job={job}
          intent={jobIntent(calls, job.id)} />)}
      </section> : null
    })}
    {after && <button onClick={() => setAfter('')}>First page</button>}
    {page?.next && <button onClick={() => setAfter(page.next)}>Next page</button>}
  </section>
}
