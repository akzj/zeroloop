import { useEffect, useLayoutEffect, useState, type RefObject } from 'react'
import { createPortal } from 'react-dom'
import { getOwnerJobDetails, type OwnerJobDetails, type ToolCall } from '../api'
import styles from './Workbench.module.css'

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
  const [frameVersion, setFrameVersion] = useState(0)
  const jobId = call.job_id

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
  }, [workspace, agent, jobId, call.job_state])

  useEffect(() => {
    function onVisible() {
      if (document.visibilityState === 'visible') setFrameVersion(current => current + 1)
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

  const exitCode = job?.exit_code ?? call.job_exit_code
  return createPortal(
    <div ref={cardRef} className={styles.toolPreview} id={id} role="region" aria-label={`${call.name} details`}
      onPointerEnter={onEnter} onPointerLeave={onLeave} onBlur={onLeave}
    >
      <div className={styles.previewTitle}>
        <strong>{call.name}</strong>
        <span>{state}{exitCode !== undefined ? ` · Exit ${exitCode}` : ''}</span>
        <button type="button" aria-label="Close tool preview" onClick={onClose}>×</button>
      </div>
      {call.intent && <p>{call.intent}</p>}
      <div className={styles.previewMeta}>
        <span>Started <time dateTime={call.at}>{new Date(call.at).toLocaleString()}</time></span>
        {call.finished_at && <span>Finished <time dateTime={call.finished_at}>{new Date(call.finished_at).toLocaleString()}</time></span>}
        {call.executor_id && <span>Executor <code>{call.executor_id}</code></span>}
        {call.recipient && <span>Recipient <code>{call.recipient}</code></span>}
        {jobId && <span>Job <code>{jobId}</code></span>}
      </div>
      {job?.preview_viewer_url ? (
        <iframe key={frameVersion} className={styles.previewFrame} title="Decrypted tool input and output"
          src={job.preview_viewer_url} referrerPolicy="no-referrer"
          sandbox="allow-same-origin allow-popups allow-popups-to-escape-sandbox" />
      ) : jobId && <p role="status">{error ? 'Could not load tool content.' : job ? 'Tool content unavailable.' : 'Loading tool content…'}</p>}
    </div>,
    document.body,
  )
}
