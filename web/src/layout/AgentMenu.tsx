import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { agentControl, compactAgent, type Agent, type AgentSnapshot } from '../api'
import { ArchiveButton } from '../pages/Archive'
import { AgentExecutorDialog } from './AgentExecutorDialog'
import { CreateAgentDialog } from './CreateAgentDialog'
import styles from './Workbench.module.css'

type Position = { x: number; y: number; origin: HTMLElement }
type Action = 'stop' | 'resume' | 'compact' | 'copy'

export function AgentMenu({ agent, snapshot, children }: {
  agent: Agent; snapshot?: AgentSnapshot; children: ReactNode
}) {
  const { workspace_id: ws, agent_id: id, name } = agent
  const [position, setPosition] = useState<Position>()
  const [editing, setEditing] = useState<Agent>()
  const [access, setAccess] = useState(false)
  const [busy, setBusy] = useState(false)
  const [notice, setNotice] = useState('')
  const menu = useRef<HTMLDivElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const menuID = useId()

  function openAt(origin: HTMLElement) {
    const rect = origin.getBoundingClientRect()
    setPosition({ x: rect.left, y: rect.bottom + 3, origin })
  }
  function close() {
    setPosition(undefined)
    position?.origin.focus({ preventScroll: true })
  }
  useLayoutEffect(() => {
    const node = menu.current
    if (!node || !position) return
    function place() {
      if (!node || !position) return
      node.style.left = Math.max(8, Math.min(position.x, window.innerWidth - node.offsetWidth - 8)) + 'px'
      node.style.top = Math.max(8, Math.min(position.y, window.innerHeight - node.offsetHeight - 8)) + 'px'
      if (!node.contains(document.activeElement)) node.querySelector('button')?.focus({ preventScroll: true })
    }
    place()
    const observer = new ResizeObserver(place)
    observer.observe(node)
    function outside(event: Event) {
      if (event.target instanceof Node && !node?.contains(event.target) && !trigger.current?.contains(event.target)) {
        setPosition(undefined)
      }
    }
    function dismiss() { setPosition(undefined) }
    document.addEventListener('pointerdown', outside, true)
    document.addEventListener('focusin', outside)
    document.addEventListener('scroll', outside, true)
    window.addEventListener('blur', dismiss)
    window.addEventListener('resize', dismiss)
    return () => {
      observer.disconnect()
      document.removeEventListener('pointerdown', outside, true)
      document.removeEventListener('focusin', outside)
      document.removeEventListener('scroll', outside, true)
      window.removeEventListener('blur', dismiss)
      window.removeEventListener('resize', dismiss)
    }
  }, [position])

  useEffect(() => {
    if (!notice) return
    const timer = window.setTimeout(() => setNotice(''), 4500)
    return () => window.clearTimeout(timer)
  }, [notice])

  async function run(action: Action) {
    if (busy) return
    close()
    setNotice('')
    setBusy(true)
    const signal = new AbortController().signal
    let result: AgentSnapshot | undefined
    try {
      if (action === 'copy') {
        await navigator.clipboard.writeText(id)
        setNotice('Agent ID copied.')
      } else if (action === 'compact') {
        const reply = await compactAgent(ws, id, signal)
        setNotice(reply.status === 'empty' ? 'Nothing to compact yet.' : 'Compaction requested.')
      } else {
        result = await agentControl(ws, id, action, signal)
        setNotice(result.state === 'stopped' ? 'Stopped. Dispatched commands may still be running.' : 'State: ' + result.state)
      }
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Request failed.')
    } finally {
      setBusy(false)
      if (action !== 'copy') window.dispatchEvent(new CustomEvent('agent-refresh', { detail: result }))
    }
  }

  return <>
    <div className={styles.agentLine} onContextMenu={event => {
      event.preventDefault()
      const origin = event.target instanceof Element && event.target.closest<HTMLElement>('a,button') || event.currentTarget
      if (!event.clientX && !event.clientY) openAt(origin)
      else setPosition({ x: event.clientX, y: event.clientY, origin })
    }} onKeyDown={event => {
      if (event.key === 'ContextMenu' || (event.shiftKey && event.key === 'F10')) {
        event.preventDefault()
        openAt(event.target as HTMLElement)
      }
    }}>
      {children}
      <button type="button" ref={trigger} className={styles.moreAgent} aria-label={'Actions for ' + name}
        aria-haspopup="menu" aria-expanded={!!position} aria-controls={position ? menuID : undefined}
        onClick={event => position ? close() : openAt(event.currentTarget)}>•••</button>
    </div>
    {position && createPortal(
      <div ref={menu} id={menuID} className={styles.agentMenu} role="menu" aria-label={'Actions for ' + name}
        onContextMenu={event => event.preventDefault()} onKeyDown={event => {
          if (event.key === 'Escape') { event.preventDefault(); close(); return }
          if (event.key === 'Tab') { close(); return }
          if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
          event.preventDefault()
          const items = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>('button:enabled'))
          const index = items.findIndex(item => item === document.activeElement)
          const next = event.key === 'Home' ? 0 : event.key === 'End' ? items.length - 1 :
            (index + (event.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length
          items[next]?.focus()
        }}>
        <div className={styles.menuTitle} title={id}>{name}{snapshot && <small>{snapshot.state}</small>}</div>
        <button role="menuitem" tabIndex={-1} onClick={() => { close(); setEditing(agent) }}>Edit agent</button>
        <button role="menuitem" tabIndex={-1} onClick={() => { close(); setAccess(true) }}>Executor access</button>
        <button role="menuitem" tabIndex={-1} disabled={busy} onClick={() => void run('copy')}>Copy agent ID</button>
        <AgentRunActions snapshot={snapshot} busy={busy} run={run} />
        <hr />
        <ArchiveButton agent={agent} state={snapshot?.state} onArchived={close} />
      </div>, document.body)}
    {editing && <CreateAgentDialog workspace={ws} agent={editing} onDismiss={() => setEditing(undefined)}
      onCreated={() => { setEditing(undefined); window.dispatchEvent(new Event('catalog-changed')) }} />}
    {access && <AgentExecutorDialog workspace={ws} agent={id} name={name} onDismiss={() => setAccess(false)} />}
    {notice && createPortal(<div className={styles.undo} role="status">{name} · {notice}</div>, document.body)}
  </>
}

export function AgentRunActions({ snapshot, busy, run }: {
  snapshot?: AgentSnapshot; busy: boolean; run: (action: Exclude<Action, 'copy'>) => void
}) {
  if (!snapshot || snapshot.state === 'unknown' || snapshot.state === 'offline') return null
  return <>
    {(snapshot.can_resume || snapshot.can_stop || snapshot.can_compact) && <hr />}
    {snapshot.can_resume && <button role="menuitem" tabIndex={-1} disabled={busy} onClick={() => run('resume')}>
      {snapshot.state === 'recovering' ? 'Retry now' : 'Resume'}</button>}
    {snapshot.can_stop && <button role="menuitem" tabIndex={-1} disabled={busy} onClick={() => run('stop')}>Stop</button>}
    {snapshot.can_compact && <button role="menuitem" tabIndex={-1} disabled={busy} onClick={() => run('compact')}>Compact context</button>}
  </>
}
