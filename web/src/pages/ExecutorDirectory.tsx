import { useEffect, useState } from 'react'
import { listRegisteredExecutors, type ExecutorDirectory as Page } from '../api'
import form from './Chat.module.css'

export function ExecutorDirectory() {
  const [cursors, setCursors] = useState([''])
  const [page, setPage] = useState<Page>()
  const [error, setError] = useState(false)
  const after = cursors.at(-1) ?? ''
  useEffect(() => {
    const controller = new AbortController()
    let timer: number | undefined
    async function refresh() {
      try {
        const result = await listRegisteredExecutors(after, controller.signal)
        if (!controller.signal.aborted) { setPage(result); setError(false) }
      } catch {
        if (!controller.signal.aborted) setError(true)
      } finally {
        if (!controller.signal.aborted) timer = window.setTimeout(refresh, 5000)
      }
    }
    void refresh()
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [after])
  return <section>
    <h2 className={form.cardTitle}>Registered Executors</h2>
    <p><a href="/v1/admin/enrollment" target="_blank" rel="noopener noreferrer">Add or verify Executor · Manage node enrollment and keys</a></p>
    <p>Connection status is independent of user and Agent access.</p>
    {error ? <p role="alert">Connection status unavailable.</p> : !page ? <p>Loading…</p> : <>
      {!page.items.length && <p>No registered Executors on this page.</p>}
      <ul>{page.items.map(node => <li key={node.id}>
        <strong>{node.name}</strong> · <code>{node.id}</code> · {node.online ? '🟢 Online' : '○ Offline'}
      </li>)}</ul>
      {cursors.length > 1 && <button className={form.button} onClick={() => { setPage(undefined); setCursors(cursors.slice(0, -1)) }}>Previous</button>}
      {page.next && <button className={form.button} onClick={() => { setPage(undefined); setCursors([...cursors, page.next!]) }}>Next</button>}
    </>}
  </section>
}
