import { useEffect, useState } from 'react'
import { api } from '../api'

export type Template = {
  model: string; base_url?: string
  reasoning_effort?: string; context_window?: number; auto_compact_limit?: number
  wire_api?: 'responses' | 'chat' | 'messages'
}
export type Profile = Template & { id: string; preset?: string }

export function profileFields(t?: Template, model = t?.model ?? '') {
  return {
    model, base: t?.base_url ?? '', wire: t?.wire_api ?? 'responses',
    effort: t?.reasoning_effort ?? '', windowSize: String(t?.context_window ?? ''),
    limit: String(t?.auto_compact_limit ?? ''),
  }
}

export function available(data: Directory, p: Profile) {
  if (p.base_url) {
    if (!p.preset || !data.templates) return true
    const template = data.templates.find(t => t.model === p.preset)
    return !!template && template.base_url === p.base_url && template.wire_api === p.wire_api
  }
  return data.models.includes(p.preset || p.model)
}
export type Directory = { enabled: boolean; models: string[]; templates?: Template[]; profiles: Profile[] }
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
  const ready = !!data && (!data.enabled || data.profiles.some(p => p.id === selected && available(data, p)))
  return { data, setData, selected, select, error, ready }
}

export type Profiles = ReturnType<typeof useProfiles>
