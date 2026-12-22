import { useEffect, useState } from 'react'
import { getOwnerJobDetails, type OwnerJobDetails, type ToolCall } from '../api'
import styles from './Workbench.module.css'

type Props = { call: ToolCall; workspace: string; agent: string }

export function ToolExecutionDetails({ call, workspace, agent }: Props) {
  const [open, setOpen] = useState(false)
  return (
    <details className={styles.execution} onToggle={event => setOpen(event.currentTarget.open)}>
      <summary>Command, input &amp; output</summary>
      {open && <ExecutionFields key={call.job_id ?? call.id} call={call} workspace={workspace} agent={agent} />}
    </details>
  )
}

function ExecutionFields({ call, workspace, agent }: Props) {
  const [job, setJob] = useState<OwnerJobDetails | null>(null)
  const [error, setError] = useState(false)
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    if (!call.job_id) return
    const controller = new AbortController()
    void getOwnerJobDetails(workspace, agent, call.job_id, controller.signal).then(next => {
      if (!controller.signal.aborted) {
        setJob(next)
        setError(false)
      }
    }).catch(() => {
      if (!controller.signal.aborted) {
        setJob(null)
        setError(true)
      }
    })
    return () => controller.abort()
  }, [workspace, agent, call.job_id, call.job_state, attempt])

  function retry() {
    setError(false)
    setAttempt(current => current + 1)
  }

  const state = job?.state ?? call.job_state ?? call.state
  const exitCode = job?.exit_code ?? call.job_exit_code
  return (
    <dl className={styles.executionFields}>
      <dt>Command</dt>
      <dd><code>{call.name}</code>{call.name === 'exec_command' && <span>Shell script is not exposed by Center.</span>}</dd>
      <dt>Input</dt>
      <dd>
        {call.executor_id && <span>Executor: <code>{call.executor_id}</code></span>}
        {call.recipient && <span>Recipient: <code>{call.recipient}</code></span>}
        {call.intent && <span>Intent: {call.intent}</span>}
        {job?.content_ref && <span>Content reference: <code>{job.content_ref}</code></span>}
        <span>Raw arguments are not available in tool history.</span>
      </dd>
      <dt>Output</dt>
      <dd>
        <span>Status: {state}</span>
        {exitCode !== undefined && <span>Exit code: <code>{exitCode}</code></span>}
        {job?.logs_ref && <span>Log reference: <code>{job.logs_ref}</code></span>}
        <span>{job?.viewer_url ? <a href={job.viewer_url} rel="noreferrer">View final output</a> : 'Final output is currently unavailable in Viewer.'}</span>
        {call.job_id && !job && !error && <span role="status">Loading job references…</span>}
        {error && (
          <>
            <span role="status">Job references could not be loaded.</span>
            <button type="button" className={styles.retryDetails} onClick={retry}>Retry</button>
          </>
        )}
      </dd>
    </dl>
  )
}
