import { useEffect, useState } from 'react'
import { api } from '../api'
import { usagePath, day, type Totals } from './usageReport'

export type Report = Totals & { today: Totals; lifetime: Totals } &
  Partial<Record<'workspaces' | 'days' | 'models' | 'agents' | 'purposes', Record<string, Totals>>>
export function useUsage(workspace?: string, agent?: string, initialRange = 1) {
  const [range, setRange] = useState(initialRange)
  const [from, setFrom] = useState(day())
  const [to, setTo] = useState(day())
  const [report, setData] = useState<{key:string;value:Report}>()
  const [failedKey, setFailedKey] = useState<string>()
  const path = usagePath(workspace, agent)
  const key = JSON.stringify([path, range, from, to])
  const data = report?.key === key ? report.value : undefined
  useEffect(() => {
    const c = new AbortController()
    async function reload() {
      if (document.hidden) return
      const query = new URLSearchParams({from: range ? day(range - 1) : from, to: range ? day() : to})
      try {
        const result = await api<Report>(path + '/usage?' + query, {signal: c.signal})
        if (!c.signal.aborted) { setData({key,value:result}); setFailedKey(undefined) }
      } catch { if (!c.signal.aborted) setFailedKey(key) }
    }
    void reload()
    const timer = setInterval(reload, 30000)
    document.addEventListener('visibilitychange', reload)
    return () => { c.abort(); clearInterval(timer); document.removeEventListener('visibilitychange', reload) }
  }, [key, path, range, from, to])
  return { data, error: failedKey === key, path, range, setRange, from, setFrom, to, setTo }
}
