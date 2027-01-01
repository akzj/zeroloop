import { useEffect, useState } from 'react'
import { api } from '../api'

export type DeepSeekOptions = {
  image_input?: boolean; harness_headers?: boolean; max_tokens?: number; temperature?: number
  stop_sequences?: string[]; stream_idle_timeout_ms?: number
  max_inline_request_image_bytes?: number; max_images_per_request?: number
}

export function deepSeekOptions(form: FormData): DeepSeekOptions | undefined {
  if (form.get('wire_api') !== 'messages') return
  const number = (key: string) => form.get(key) ? Number(form.get(key)) : undefined
  const toggle = (key: string) => form.get(key) ? form.get(key) === 'true' : undefined
  const stop = String(form.get('stop_sequences') ?? '').split(/\r?\n/).filter(Boolean)
  return {
    image_input: toggle('image_input'), harness_headers: toggle('harness_headers'),
    max_tokens: number('max_tokens'), temperature: number('temperature'),
    stop_sequences: stop.length ? stop : undefined, stream_idle_timeout_ms: number('stream_idle_timeout_ms'),
    max_inline_request_image_bytes: number('max_inline_request_image_bytes'),
    max_images_per_request: number('max_images_per_request'),
  }
}

export type Template = {
  deepseek?: DeepSeekOptions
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
    deepseek: t?.deepseek,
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

export function deleteProfile(id: string): Promise<Directory> {
  return api(path + '/' + encodeURIComponent(id), {
    method: 'DELETE', headers: { 'Content-Type': 'application/json' }, body: '{}',
  })
}

export function useProfiles(initial = '') {
  const [data, setData] = useState<Directory>()
  const [error, setError] = useState(false)
  const [selected, select] = useState(initial)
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
