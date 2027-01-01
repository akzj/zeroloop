import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { historyPage, type Agent, type ChatMessage, type ChatPage } from '../api'
import { useCatalog } from '../layout/catalog'
import { useWorkspaceContext } from '../layout/useWorkspaceContext'
import styles from './Chat.module.css'

const path = (ws: string, id: string, at?: string) =>
  `/app/workspaces/${encodeURIComponent(ws)}/agents/${encodeURIComponent(id)}${at ? `?at=${encodeURIComponent(at)}` : ''}`

// The live stream retains its own absolute cursor. An older page can be
// adjacent to it, or separated by a gap after a deep link.
export function historySlice(page: ChatPage, first: number) {
  const start = page.next - page.messages.length
  const end = Math.min(first, page.next)
  if (start < 0 || start >= end) throw new Error('Invalid history page')
  return { start, end, messages: page.messages.slice(0, end - start) }
}

type Window = ReturnType<typeof historySlice>
export function useHistoryWindow(ws: string, agent: string, state: string | undefined, first: number | undefined,
  live: ChatMessage[]) {
  const area = useRef<HTMLDivElement>(null)
  const bottom = useRef(true)
  const { rows } = useCatalog()
  const agents = useMemo(() => rows.find(row => row.workspace.id === ws)?.agents ?? [], [rows, ws])
  const current = agents.find(a => a.agent_id === agent)
  const { search, key } = useLocation()
  const at = new URLSearchParams(search).get('at')
  const [page, setPage] = useState<Window>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<'anchor' | 'older' | 'newer'>()
  const [retry, setRetry] = useState(0)
  const pin = useRef<{ top: number; height: number } | null>(null)
  const request = useRef<AbortController | null>(null)
  const jumped = useRef('')
  const context = useWorkspaceContext(ws, true, `${agent}-${state}`, state === 'compacting', agent)
  const boundaries = context.get(agent)?.boundaries ?? []
  const byReply = useMemo(() => {
    const result = new Map<string, number>()
    context.get(agent)?.boundaries?.forEach((b, i) => { if (b.reply) result.set(b.reply, i) })
    return result
  }, [context, agent])
  const children = useMemo(() => {
    const result = new Map<string, Agent[]>()
    for (const child of agents) if (child.branch?.agent_id === agent) {
      const id = child.branch.message_id
      result.set(id, [...(result.get(id) ?? []), child])
    }
    return result
  }, [agents, agent])
  const messages = useMemo(() => page ? [...page.messages, ...live] : live, [page, live])
  const target = at && messages.some(m => m.id === at)
  const available = first ?? 0
  useEffect(() => () => request.current?.abort(), [])
  useEffect(() => {
    if (!at || target || !available) return
    const controller = new AbortController()
    request.current?.abort()
    request.current = controller
    queueMicrotask(() => {
      if (!controller.signal.aborted) { setBusy(true); setError(undefined) }
    })
    void historyPage(ws, agent, { at }, controller.signal).then(data => {
      if (controller.signal.aborted) return
      const older = historySlice(data, available)
      if (!older.messages.some(m => m.id === at)) throw new Error('Unknown anchor')
      setPage(older)
    }).catch(() => { if (!controller.signal.aborted) setError('anchor') })
      .finally(() => { if (!controller.signal.aborted) setBusy(false) })
    return () => {
      controller.abort()
      if (request.current === controller) queueMicrotask(() => {
        if (request.current === controller) setBusy(false)
      })
    }
  }, [ws, agent, at, key, available, target, retry])

  useLayoutEffect(() => {
    const el = area.current
    if (el && bottom.current) el.scrollTop = el.scrollHeight
  }, [messages.length])
  useLayoutEffect(() => {
    const el = area.current
    if (!el?.lastElementChild) return
    const observer = new ResizeObserver(() => {
      if (bottom.current) el.scrollTop = el.scrollHeight
    })
    observer.observe(el.lastElementChild)
    return () => observer.disconnect()
  }, [])
  useLayoutEffect(() => {
    const el = area.current
    if (!el) return
    if (pin.current) {
      el.scrollTop = pin.current.top + el.scrollHeight - pin.current.height
      pin.current = null
    }
    if (at && target && jumped.current !== key) {
      const row = document.getElementById(`message-${at}`)
      if (row) {
        jumped.current = key
        bottom.current = false
        row.scrollIntoView({ block: 'center' })
        row.focus({ preventScroll: true })
      }
    }
  }, [area, bottom, page, at, key, target])

  async function load(forward = false) {
    if (busy) return
    const before = forward && page ? Math.min(available, page.end + 100) : page?.start ?? available
    if (!before) return
    const controller = new AbortController()
    request.current = controller
    setBusy(true)
    setError(undefined)
    try {
      const result = historySlice(await historyPage(ws, agent, { before }, controller.signal), before)
      if (controller.signal.aborted || !area.current) return
      if (result.end !== before) throw new Error('Incomplete page')
      bottom.current = false
      if (forward && page) {
        setPage({ ...page, end: before, messages: [...page.messages, ...result.messages.slice(page.end - result.start)] })
      } else {
        pin.current = { top: area.current.scrollTop, height: area.current.scrollHeight }
        setPage({ ...result, end: page?.end ?? before, messages: [...result.messages, ...(page?.messages ?? [])] })
      }
    } catch { if (!controller.signal.aborted) setError(forward ? 'newer' : 'older') }
    finally { if (!controller.signal.aborted) setBusy(false) }
  }
  const origin = current?.branch
  const source = agents.find(a => a.agent_id === origin?.agent_id)
  const sourceLink = origin && <Link to={path(ws, origin.agent_id, origin.message_id)}>View original · {source?.name ?? origin.agent_id}</Link>
  function jump(latest: boolean) {
    const el = area.current
    if (el) {
      bottom.current = latest
      el.scrollTop = latest ? el.scrollHeight : 0
    }
  }
  const navigation = <button type="button" title="Go to history and context intervals" onClick={() => jump(false)}>History</button>
  const top = <div className={styles.historyNav}>
    {origin && <span>Branched from {sourceLink}</span>}
    {boundaries.length > 0 && <details>
      <summary>Context intervals · {boundaries.length + 1}</summary>
      {boundaries.map((item, index) => {
        const label = `Context ${index + 1} · #${index ? boundaries[index - 1].through + 1 : 1}–${item.through}`
        return item.reply ? <Link key={index} to={path(ws, agent, item.reply)}>{label}</Link> : <span key={index}>{label}</span>
      })}
      <span>Current · #{boundaries[boundaries.length - 1].through + 1} onwards</span>
    </details>}
    {(page?.start ?? available) > 0 && <button disabled={busy} onClick={() => void load()}>Load earlier messages</button>}
    {messages.length > 0 && <button onClick={() => jump(true)}>Latest</button>}
    {busy && <span role="status">Loading history…</span>}
    {error && <button onClick={() => error === 'anchor' ? setRetry(n => n + 1) : void load(error === 'newer')}>History unavailable · Retry</button>}
  </div>
  function below(message: ChatMessage, index: number) {
    const branches = children.get(message.id)
    const boundary = byReply.get(message.id) ?? -1
    return <>
      {branches && <details className={styles.branches}>
        <summary>{branches.length} {branches.length === 1 ? 'branch' : 'branches'}</summary>
        {branches.map(child => <Link key={child.agent_id} to={path(ws, child.agent_id, message.id)}>{child.name}</Link>)}
      </details>}
      {origin?.message_id === message.id && <div className={styles.historyLine}>Branch point {sourceLink}</div>}
      {boundary >= 0 && <div className={styles.historyLine}>Context {boundary + 1} compacted · #{boundaries[boundary].through}</div>}
      {page && page.end < available && index === page.messages.length - 1 && <div className={styles.historyNav}>
        <button disabled={busy} onClick={() => void load(true)}>Load newer messages · {available - page.end} remaining</button>
      </div>}
    </>
  }
  function onScroll(el: HTMLDivElement) {
    bottom.current = el.scrollHeight - el.clientHeight - el.scrollTop <= 2
  }
  return { messages, navigation, top, below, at, transcript: area, onScroll }
}
