import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { NavLink } from 'react-router-dom'
import type { AgentContext as Usage } from '../api'
import styles from './AgentContext.module.css'

type LinkProps = {
  to: string
  title: string
  selectChat: () => void
  className: (active: boolean) => string
  usage?: Usage
  children: ReactNode
}

export function AgentContextLink({ to, title, selectChat, className, usage, children }: LinkProps) {
  const [anchor, setAnchor] = useState<HTMLAnchorElement | null>(null)
  const id = useId()
  const percent = usage ? contextPercent(usage) : undefined

  useEffect(() => {
    if (!anchor) return
    const hide = () => setAnchor(null)
    const onKey = (event: KeyboardEvent) => { if (event.key === 'Escape') hide() }
    window.addEventListener('keydown', onKey)
    window.addEventListener('resize', hide)
    window.addEventListener('scroll', hide, true)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', hide)
      window.removeEventListener('scroll', hide, true)
    }
  }, [anchor])

  return (
    <>
      <NavLink
        onPointerLeave={() => {
          if (!anchor?.matches(':focus-visible')) setAnchor(null)
        }}
        end
        to={to}
        title={title}
        className={({ isActive }) => className(isActive)}
        aria-describedby={anchor ? id : undefined}
        onClick={() => { setAnchor(null); selectChat() }}
        onBlur={() => setAnchor(null)}
        onFocus={event => {
          if (event.currentTarget.matches(':focus-visible')) setAnchor(event.currentTarget)
        }}
        onPointerEnter={event => {
          if (event.pointerType !== 'touch') setAnchor(event.currentTarget)
        }}
      >
        {children}
        <span
          className={styles.ring}
          style={percent === undefined ? undefined : {
            background: `conic-gradient(${percent >= 90 ? '#e39766' : '#9aabf5'} ${Math.min(100, percent)}%, #42434c 0)`,
          }}
          role="img"
          aria-label={percent === undefined ? 'Context usage percentage unavailable' : `Context usage ${Math.round(percent)}%`}
        />
      </NavLink>
      {anchor && <ContextCard id={id} anchor={anchor} usage={usage} />}
    </>
  )
}

function ContextCard({ id, anchor, usage }: { id: string; anchor: HTMLElement; usage?: Usage }) {
  const cardRef = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const card = cardRef.current
    if (!card) return
    const row = anchor.getBoundingClientRect()
    const edge = 8
    const width = document.documentElement.clientWidth
    const height = document.documentElement.clientHeight
    const left = row.right + card.offsetWidth <= width - edge ? row.right : row.left - card.offsetWidth
    card.style.left = `${Math.max(edge, Math.min(left, width - card.offsetWidth - edge))}px`
    card.style.top = `${Math.max(edge, Math.min(row.top, height - card.offsetHeight - edge))}px`
  }, [anchor, usage])

  const percent = usage ? contextPercent(usage) : undefined
  const filled = Math.min(100, percent ?? 0)
  const input = usage?.context_window ? Math.max(0, Math.min(filled, usage.input_tokens / usage.context_window * 100)) : 0
  return createPortal(
    <div ref={cardRef} role="tooltip" id={id} className={styles.card}>
      <div className={styles.heading}>Context usage</div>
      {usage ? <>
        <div className={styles.totals}>
          <span>{percent === undefined ? 'Window unavailable' : `${Math.round(percent)}% used`}</span>
          <span>{tokens(usage.total_tokens)}{usage.context_window ? ` / ${tokens(usage.context_window)}` : ''} tokens</span>
        </div>
        {percent !== undefined && <div className={styles.bar} aria-hidden="true">
          <span style={{ width: `${input}%` }} />
          <span style={{ width: `${filled - input}%` }} />
        </div>}
        <dl className={styles.breakdown}>
          <dt className={styles.input}>Input</dt><dd>{tokens(usage.input_tokens)}</dd>
          {usage.cached_tokens !== undefined && <><dt className={styles.subset}>Cached input</dt><dd>{tokens(usage.cached_tokens)}</dd></>}
          <dt className={styles.output}>Output</dt><dd>{tokens(usage.output_tokens)}</dd>
          {usage.reasoning_tokens !== undefined && <><dt className={styles.subset}>Reasoning output</dt><dd>{tokens(usage.reasoning_tokens)}</dd></>}
          {usage.auto_compact_limit ? <><dt>Auto-compact at</dt><dd>{tokens(usage.auto_compact_limit)}</dd></> : null}
        </dl>
        <div className={styles.sample}>Last model response{usage.model ? ` · ${usage.model}` : ''}</div>
      </> : <p className={styles.empty}>No context measurement yet.</p>}
    </div>,
    document.body,
  )
}

function contextPercent(usage: Usage) {
  return usage.context_window && usage.context_window > 0
    ? Math.max(0, usage.total_tokens / usage.context_window * 100)
    : undefined
}

const formatter = new Intl.NumberFormat(undefined, { notation: 'compact', maximumFractionDigits: 1 })
function tokens(value: number) {
  return formatter.format(value)
}
