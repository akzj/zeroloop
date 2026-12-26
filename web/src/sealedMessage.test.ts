import { afterEach, expect, it, vi } from 'vitest'
import { getImageKey, postMessage } from './api'

afterEach(() => { vi.unstubAllGlobals() })

it('keeps the text and raw key out of Viewer key requests and Center uploads', async () => {
  const request = vi.fn().mockResolvedValue({ ok: true, json: async () => ({}) })
  vi.stubGlobal('fetch', request)
  await getImageKey('https://viewer.example', 'ws', 'a', 'm', 0, new AbortController().signal)
  const ref = { format: 4 as const, direction: 'user' as const, version: 'v', wrapped: 'wrapped', count: 0, digest: '' }
  await postMessage('ws', 'a', 'm', { ref, sealed: 'ciphertext' })
  expect(JSON.parse(request.mock.calls[0][1].body)).toEqual({ scope: { workspace_id: 'ws', agent_id: 'a', id: 'm' }, count: 0, format: 4 })
  expect(JSON.parse(request.mock.calls[1][1].body)).toEqual({ id: 'm', ref, sealed: 'ciphertext' })
})
