import { useEffect, useState } from 'react'
import { api } from '../api'

export type Profile = { id: string; model: string }
export type Directory = { enabled: boolean; models: string[]; profiles: Profile[] }
export const path = '/v1/llm-profiles'

export function useProfiles() {
  const [data, setData] = useState<Directory>()
  const [error, setError] = useState(false)
  const [selected, select] = useState('')
  useEffect(() => {
    const c = new AbortController()
    void api<Directory>(path, { signal: c.signal, cache: 'no-store' }).then(result => {
      if (!c.signal.aborted) setData(result)
    }).catch(() => { if (!c.signal.aborted) setError(true) })
    return () => c.abort()
  }, [])
  const ready = !!data && (!data.enabled || data.profiles.some(p => p.id === selected && data.models.includes(p.model)))
  return { data, setData, selected, select, error, ready }
}

export type Profiles = ReturnType<typeof useProfiles>
