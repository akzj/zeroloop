import { useLayoutEffect, useRef } from 'react'
import { createPortal } from 'react-dom'
import styles from './Workbench.module.css'

export function ToolIntentCard({ id, anchor, intent }: { id: string; anchor: HTMLElement; intent?: string }) {
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const card = ref.current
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
  }, [anchor, intent])

  return createPortal(
    <div ref={ref} className={styles.intentCard} id={id} role="tooltip">
      <strong>Tool intent</strong>
      <p>{intent || 'No intent was recorded for this call.'}</p>
    </div>,
    document.body,
  )
}
