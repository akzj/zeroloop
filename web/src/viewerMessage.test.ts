import { afterEach, expect, it, vi } from 'vitest'
import { readViewerMessage } from './api'

const url = 'https://viewer.test/images/ws/a/m'
const signal = new AbortController().signal
afterEach(() => vi.unstubAllGlobals())

it('reads the message from Viewer without caching or following redirects', async () => {
  const message = { text: '**你好**', images: ['data:image/png;base64,AA=='] }
  const request = vi.fn().mockResolvedValue(Response.json(message))
  vi.stubGlobal('fetch', request)
  await expect(readViewerMessage(url, signal)).resolves.toEqual(message)
  expect(request).toHaveBeenCalledWith(url + '?format=json', expect.objectContaining({
    signal, credentials: 'include', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer',
  }))
})

it('distinguishes a missing Viewer session from a denied message', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(new Response(null, { status: 401 }))
    .mockResolvedValueOnce(new Response(null, { status: 403 })))
  await expect(readViewerMessage(url, signal)).resolves.toBeNull()
  await expect(readViewerMessage(url, signal)).rejects.toThrow()
})

it.each(['https://example.test/tracker', 'data:image/svg+xml;base64,AA=='])('rejects untrusted image source %s', async src => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(Response.json({ text: '', images: [src] })))
  await expect(readViewerMessage(url, signal)).rejects.toThrow()
})
