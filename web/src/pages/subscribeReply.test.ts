import { afterEach, expect, it, vi } from 'vitest'
import { subscribeReply } from './subscribeReply'

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

it('resumes from the last UTF-8 byte, repairs gaps and separates retries', () => {
  vi.useFakeTimers()
  vi.stubGlobal('window', globalThis)
  const streams: Source[] = []
  class Source {
    close = vi.fn()
    onmessage!: (event: { data: string }) => void
    onerror!: () => void
    url: string
    constructor(url: string, opts: EventSourceInit) {
      this.url = url
      expect(opts.withCredentials).toBe(true)
      streams.push(this)
    }
    send(attempt: string, offset: number, delta: string) {
      this.onmessage({ data: JSON.stringify({ attempt, offset, delta }) })
    }
  }
  vi.stubGlobal('EventSource', Source)
  const drafts: string[] = []
  const url = 'https://viewer.test/v1/replies/ws/a/stream'
  const close = subscribeReply(url, text => drafts.push(text))
  const first = streams[0]
  expect(first.url).toBe(url)
  first.send('a', 0, '你')
  first.send('a', 3, '🙂')
  first.onerror()
  expect(first.close).toHaveBeenCalled()
  vi.advanceTimersByTime(2000)
  expect(streams[1].url).toBe(url + '?attempt=a&offset=7')
  streams[1].send('a', 7, '好')
  first.send('a', 7, 'stale')
  streams[1].send('a', 12, 'gap')
  vi.advanceTimersByTime(2000)
  expect(streams[2].url).toBe(url + '?attempt=a&offset=10')
  streams[2].send('a', 10, '！')
  streams[2].send('b', 0, 'retry')
  streams[2].onmessage({ data: '{"clear":true}' })
  close()
  streams[2].onerror()
  vi.advanceTimersByTime(3000)
  expect(streams).toHaveLength(3)
  expect(drafts).toEqual(['你', '你🙂', '', '你🙂好', '', '你🙂好！', 'retry', ''])
})
