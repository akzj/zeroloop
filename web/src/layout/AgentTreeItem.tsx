import { useEffect, useRef, useState, type ReactNode } from 'react'
import { listAgentExecutorAccess, type AgentExecutorPermission } from '../api'
import { active, groupExecutors } from './executorAccess'
import styles from './Workbench.module.css'

export function AgentTreeItem({ workspace, agent, children }: {
  workspace: string; agent: string; children: ReactNode
}) {
  const row = useRef<HTMLLIElement>(null)
  const [permissions, setPermissions] = useState<AgentExecutorPermission[]>([])
  const [failed, setFailed] = useState(false)
  const [now, setNow] = useState(Date.now)

  useEffect(() => {
    let visible = false
    let request: AbortController | undefined
    let timer: number | undefined
    function refresh() {
      window.clearTimeout(timer)
      request?.abort()
      if (!visible || document.hidden) return
      setNow(Date.now())
      request = new AbortController()
      const { signal } = request
      void listAgentExecutorAccess(workspace, agent, signal).then(entries => {
        if (signal.aborted) return
        setPermissions(entries)
        setFailed(false)
        setNow(Date.now())
      }).catch(() => {
        if (!signal.aborted) setFailed(true)
      }).finally(() => {
        if (!signal.aborted) timer = window.setTimeout(refresh, 15000)
      })
    }
    function changed(event: Event) {
      const detail = (event as CustomEvent).detail
      if (detail.workspace === workspace && detail.agent === agent) refresh()
    }
    const observer = new IntersectionObserver(([entry]) => {
      visible = entry.isIntersecting
      refresh()
    })
    observer.observe(row.current!)
    document.addEventListener('visibilitychange', refresh)
    window.addEventListener('executor-access-changed', changed)
    return () => {
      observer.disconnect()
      document.removeEventListener('visibilitychange', refresh)
      window.removeEventListener('executor-access-changed', changed)
      window.clearTimeout(timer)
      request?.abort()
    }
  }, [workspace, agent])

  useEffect(() => {
    const deadlines = permissions.flatMap(p => p.expires_at && active(p, now) ? [Date.parse(p.expires_at)] : [])
    if (!deadlines.length) return
    const timer = window.setTimeout(() => setNow(Date.now()), Math.min(2147483647, Math.max(0, Math.min(...deadlines) - Date.now())))
    return () => window.clearTimeout(timer)
  }, [permissions, now])

  return <li ref={row}>
    {children}
    {failed ? <div className={styles.executorError}>Executor status unavailable</div> :
      <ExecutorRows permissions={permissions} now={now} agent={agent} />}
  </li>
}

export function ExecutorRows({ permissions, now, agent }: {
  permissions: AgentExecutorPermission[]; now: number; agent: string
}) {
  const groups = groupExecutors(permissions, now).filter(group => group.authorized)
  if (!groups.length) return null
  return <ul className={styles.executorTree} aria-label={`Authorized Executors for ${agent}`}>
    {groups.map(({ entries }) => {
      const node = entries[0]
      const operations = entries.filter(p => active(p, now)).map(p => p.operation).join(', ')
      const title = [node.executor_name, node.executor_id, node.environment, node.purpose, operations].filter(Boolean).join(' · ')
      return <li key={node.executor_id} title={title}>
        <svg aria-hidden="true" viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" strokeWidth="1.25" strokeLinecap="round">
          <rect x="1" y="2" width="14" height="10" rx="2" />
          <path d="M4 5l2 2-2 2m4 0h3M6 14h4" />
        </svg>
        <span className={styles.ellipsis}>{node.executor_name || node.executor_id}</span>
        <span className={styles.machineStatus} data-online={node.online}>{node.online ? 'Online' : 'Offline'}</span>
      </li>
    })}
  </ul>
}
