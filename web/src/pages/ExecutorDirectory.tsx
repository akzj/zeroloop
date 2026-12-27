import { useEffect, useState } from 'react'
import { listRegisteredExecutors, listAccessWorkspaces, type AccessWorkspace, type ExecutorDirectory } from '../api'
import { allPages } from './accessOptions'

export function useAccessDirectory(refresh: number) {
  const [nodes, setNodes] = useState<ExecutorDirectory['items']>()
  const [rows, setRows] = useState<AccessWorkspace[]>()
  const [nodeError, setNodeError] = useState(false)
  const [userError, setUserError] = useState(false)
  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    let timer: number | undefined
    async function poll() {
      try {
        const result = await allPages(listRegisteredExecutors, signal)
        if (!signal.aborted) { setNodes(result); setNodeError(false) }
      } catch {
        if (!signal.aborted) setNodeError(true)
      } finally {
        if (!signal.aborted) timer = window.setTimeout(poll, 5000)
      }
    }
    void poll()
    void allPages(listAccessWorkspaces, signal).then(result => {
      if (!signal.aborted) { setRows(result); setUserError(false) }
    }).catch(() => { if (!signal.aborted) setUserError(true) })
    return () => { controller.abort(); window.clearTimeout(timer) }
  }, [refresh])
  return { nodes, rows, unavailable: nodeError || userError }
}
