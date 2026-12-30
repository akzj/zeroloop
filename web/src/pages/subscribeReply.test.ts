import { afterEach, expect, it, vi } from 'vitest'
import { subscribeReply } from './subscribeReply'

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

// Go cipher.NewGCMWithRandomNonce fixtures with a 32-byte zero test key.
// The AAD binds ws/a, the item ID and the starting UTF-8 byte offset.
const sealed = [
  'uTzLBk/uDJDyZLIcY/0Xs1mZud6U4F/4D4fcAppi3g==',
  'SWivqyAAKOFnZ4SCeFrfkYPiaqg41nE12Wl5G4RCnDM=',
  'rD33DJeCIb8ZRMb7LEN5XKmjpgwMZhdMMTRU6jcZ9g==',
  'Ic0/iHKPX4eN2VlszHMxOSPiQWan12F+IqzTzeA9gQ==',
  'mEOCyCX0TSiKxnDcyba6lioXL7MO39qPMUZXW+/nz0eP',
]

function fixture(onComplete?: () => void) {
  vi.useFakeTimers()
  vi.stubGlobal('window', globalThis)
  const streams: Source[] = []
  class Source {
    close = vi.fn()
    onmessage!: (event: { data: string }) => void
    onerror!: () => void
    url: string
    constructor(url: string) {
      this.url = url
      streams.push(this)
    }
    send(attempt: string, offset: number, index: number) {
      this.onmessage({ data: JSON.stringify({ attempt, offset, sealed: sealed[index] }) })
    }
  }
  vi.stubGlobal('EventSource', Source)
  const fetchKey = vi.fn(async () => new Response(new Uint8Array(32)))
  vi.stubGlobal('fetch', fetchKey)
  const drafts: string[] = []
  const close = subscribeReply('https://viewer.test', 'ws', 'a', text => drafts.push(text), onComplete)
  return { close, drafts, streams, fetchKey }
}

it('decrypts in order, resumes by byte, repairs gaps and separates attempts', async () => {
  const { streams, drafts, close, fetchKey } = fixture()
  const url = '/v1/workspaces/ws/agents/a/reply-stream'
  const first = streams[0]
  expect(first.url).toBe(url)
  first.send('a', 0, 0)
  first.send('a', 3, 1)
  await vi.waitFor(() => expect(drafts).toEqual(['你', '你🙂']))
  expect(fetchKey).toHaveBeenCalledTimes(1)
  expect(fetchKey).toHaveBeenCalledWith('https://viewer.test/v1/replies/ws/a/keys/a',
    expect.objectContaining({ credentials: 'include', cache: 'no-store', redirect: 'error' }))
  first.onerror()
  expect(first.close).toHaveBeenCalled()
  vi.advanceTimersByTime(2000)
  expect(streams[1].url).toBe(url + '?attempt=a&offset=7')
  streams[1].send('a', 7, 2)
  first.send('a', 7, 2)
  streams[1].send('a', 12, 3)
  await vi.waitFor(() => expect(streams[1].close).toHaveBeenCalled())
  vi.advanceTimersByTime(2000)
  expect(streams[2].url).toBe(url + '?attempt=a&offset=10')
  streams[2].send('a', 10, 3)
  streams[2].send('b', 0, 4)
  streams[2].onmessage({ data: '{"clear":true}' })
  await vi.waitFor(() => expect(drafts).toEqual(['你', '你🙂', '', '你🙂好', '', '你🙂好！', 'retry', '']))
  close()
  streams[2].onerror()
  vi.advanceTimersByTime(3000)
  expect(streams).toHaveLength(3)
})

it('rejects ciphertext bound to a different attempt', async () => {
  const { streams, drafts, close } = fixture()
  streams[0].send('b', 0, 0)
  await vi.waitFor(() => expect(streams[0].close).toHaveBeenCalled())
  expect(drafts).toEqual([''])
  close()
})

it('hands off a finished draft without blanking the Markdown, but clears on disconnect', async () => {
  const complete = vi.fn()
  const { streams, drafts, close } = fixture(complete)
  const stream = streams[0]
  stream.send('a', 0, 0)
  stream.onmessage({ data: '{"clear":true}' })
  await vi.waitFor(() => expect(complete).toHaveBeenCalledTimes(1))
  expect(drafts).toEqual(['你'])
  stream.onerror()
  expect(drafts).toEqual(['你', ''])
  close()
})
