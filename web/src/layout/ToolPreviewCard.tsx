import { ownsJob, targetJobProgress } from './toolCallProgress'
import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { getOwnerJobDetails, type OwnerJobDetails, type ToolCall } from '../api'
import { ToolTrace } from './ToolTrace'
import { CancelJob } from './JobControls'
import styles from './Workbench.module.css'

const timestamp = new Intl.DateTimeFormat(undefined, {
  year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
  second: '2-digit', fractionalSecondDigits: 3,
})

type Props = {
  id: string
  anchor: HTMLElement
  cardRef: RefObject<HTMLDivElement | null>
  call: ToolCall
  workspace: string
  agent: string
  state: string
  onEnter: () => void
  onLeave: () => void
  onClose: () => void
}

export function ToolPreviewCard({ id, anchor, cardRef, call, workspace, agent, state, onEnter, onLeave, onClose }: Props) {
  const [job, setJob] = useState<OwnerJobDetails | null>(null)
  const [error, setError] = useState(false)
  const [reload, setReload] = useState(0)
  const [frame, setFrame] = useState<{ key: string; height: number }>()
  const frameRef = useRef<HTMLIFrameElement>(null)
  const jobId = call.job_id
  const frameKey = `${jobId}:${job?.state}:${job?.snapshot_bytes ?? 0}:${reload}`
  const frameHeight = frame?.key === frameKey ? frame.height : undefined

  useEffect(() => {
    function onMessage(event: MessageEvent) {
      if (!frameRef.current || event.source !== frameRef.current.contentWindow) return
      const data = event.data as { type?: unknown; height?: unknown } | null
      if (!data || data.type !== 'zeroloop-preview-height' || typeof data.height !== 'number' || !Number.isFinite(data.height)) return
      setFrame({ key: frameKey, height: Math.max(48, Math.min(20000, Math.ceil(data.height))) })
    }
    window.addEventListener('message', onMessage)
    return () => window.removeEventListener('message', onMessage)
  }, [frameKey])

  useEffect(() => {
    if (!jobId) return
    const controller = new AbortController()
    void getOwnerJobDetails(workspace, agent, jobId, controller.signal).then(next => {
      if (!controller.signal.aborted) {
        setJob(next)
        setError(false)
      }
    }).catch(() => {
      if (!controller.signal.aborted) setError(true)
    })
    return () => controller.abort()
  }, [workspace, agent, jobId, call.job_state, call.job_cancel_requested, call.job_output_bytes, reload])

  useEffect(() => {
    function onVisible() {
      if (document.visibilityState === 'visible') setReload(current => current + 1)
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [])

  useLayoutEffect(() => {
    const card = cardRef.current
    if (!card) return
    function place() {
      if (!card) return
      const edge = 8
      const width = document.documentElement.clientWidth
      const height = document.documentElement.clientHeight
      const row = anchor.getBoundingClientRect()
      const leftOfRow = row.left - card.offsetWidth >= edge
      const left = leftOfRow ? row.left - card.offsetWidth : row.right - card.offsetWidth
      const top = leftOfRow ? row.top + (row.height - card.offsetHeight) / 2 :
        row.bottom + card.offsetHeight <= height - edge ? row.bottom : row.top - card.offsetHeight
      card.style.left = `${Math.max(edge, Math.min(left, width - card.offsetWidth - edge))}px`
      card.style.top = `${Math.max(edge, Math.min(top, height - card.offsetHeight - edge))}px`
    }
    place()
    const sizes = new ResizeObserver(place)
    sizes.observe(card)
    window.addEventListener('resize', place)
    window.addEventListener('scroll', place, true)
    return () => {
      sizes.disconnect()
      window.removeEventListener('resize', place)
      window.removeEventListener('scroll', place, true)
    }
  }, [anchor, cardRef])

  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    if (call.job_state !== 'accepted') return
    const timer = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(timer)
  }, [call.job_state])
  const exitCode = job?.exit_code ?? call.job_exit_code
  return createPortal(
    <div ref={cardRef} className={styles.toolPreview} id={id} role="region" aria-label={`${call.name} details`}
      onPointerEnter={onEnter} onPointerLeave={onLeave} onBlur={onLeave}
    >
      <div className={styles.previewTitle}>
        <strong>{call.name}</strong>
        <span>{state}{!ownsJob(call) && targetJobProgress(call) && ` · Job: ${targetJobProgress(call)?.state}`}{exitCode !== undefined ? ` · Exit ${exitCode}` : ''}</span>
        <button type="button" aria-label="Close tool preview" onClick={onClose}>×</button>
      </div>
      {jobId && !call.job_cancel_requested && <CancelJob key={jobId} workspace={workspace} agent={agent}
        id={jobId} state={call.job_state} requested={job?.cancel_requested} />}
      {call.intent && <p>{call.intent}</p>}
      <div className={styles.previewMeta}>
        <span>Started <time dateTime={call.at}>{timestamp.format(new Date(call.at))}</time></span>
        {call.finished_at && <span>Tool returned <time dateTime={call.finished_at}>{timestamp.format(new Date(call.finished_at))}</time></span>}
        {call.executor_id && <span>Executor <code>{call.executor_id}</code>{job?.executor_environment && ` · ${job.executor_environment}`}</span>}
        {call.recipient && <span>Recipient <code>{call.recipient}</code></span>}
        {job?.timeout_sec && <span>Execution limit {job.timeout_sec}s
          {job.dispatched_at && call.job_state === 'accepted' && ` · ${Math.max(0, (now - Date.parse(job.dispatched_at)) / 1000).toFixed(3)}s since dispatch`}</span>}
        {jobId && <span>Job <code>{jobId}</code></span>}
      </div>
      <ToolTrace key={call.id} call={call} />
      {call.job_state === 'result_unknown' && (
        <p role="status">No final result was confirmed for this execution.</p>
      )}
      {error ? <p role="status">Could not load tool content. <button type="button" onClick={() => setReload(current => current + 1)}>Retry</button></p> : job?.preview_viewer_url ? (
        <iframe ref={frameRef} key={frameKey} className={styles.previewFrame} title="Decrypted tool input and output"
          src={job.preview_viewer_url} referrerPolicy="no-referrer"
          style={frameHeight === undefined ? undefined : { height: frameHeight }}
          sandbox="allow-scripts allow-same-origin allow-popups allow-popups-to-escape-sandbox" />
      ) : jobId && <p role="status">{job ? 'Tool content unavailable.' : 'Loading tool content…'}</p>}
    </div>,
    document.body,
  )
}
