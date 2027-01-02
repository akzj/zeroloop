import { expect, it, vi } from 'vitest'
import type { AgentSnapshot } from '../api'
import { newer, subscribeAgentStates, agentStateKey } from './useAgentStates'

it('requires snapshots to change instances and ignores out-of-order observations', () => {
  const current = { instance: 'new', sequence: 7 } as AgentSnapshot
  expect(newer(current, { instance: 'old', sequence: 20 }, false)).toBe(false)
  expect(newer(current, { instance: 'new', sequence: 5 }, true)).toBe(false)
  expect(newer(current, { instance: 'new', sequence: 8 }, false)).toBe(true)
  expect(newer(current, { instance: 'new', sequence: 7, last_skill: 'implementation v3' }, true)).toBe(true)
  expect(newer(current, { instance: 'new', sequence: 7 }, false)).toBe(false)
  expect(newer(current, { instance: 'restart', sequence: 1 }, true)).toBe(true)
})

it('reconciles a dropped SSE update and a restarted worker after reconnect', async () => {
  vi.useFakeTimers()
  const stream = Object.assign(new EventTarget(), {
    onerror: () => {}, onopen: () => {}, onmessage: (_event: {data: string}) => {}, close: vi.fn(),
  })
  vi.stubGlobal('EventSource', class { constructor() { return stream } })
  vi.stubGlobal('document', new EventTarget())
  vi.stubGlobal('window', Object.assign(new EventTarget(), { setInterval, clearInterval, setTimeout, clearTimeout }))
  let current = { workspace_id: 'ws', agent_id: 'a', state: 'thinking', instance: 'first', sequence: 1 }
  vi.stubGlobal('fetch', async () => Response.json([current]))
  let data: Record<string, AgentSnapshot> = {}
  const key = agentStateKey('ws', 'a')
  const catalog = vi.fn()
  window.addEventListener('catalog-changed', catalog)
  const close = subscribeAgentStates(['ws'], new Set(), 'ws', fn => { data = fn(data) })
  try {
    await vi.advanceTimersByTimeAsync(1)
    expect(data[key].state).toBe('thinking')
    for (const state of ['responding', 'executing', 'thinking']) {
      current = { ...current, state, sequence: current.sequence + 1 }
      stream.onmessage({ data: JSON.stringify(current) })
      expect(data[key].state).toBe(state)
    }
    current = { ...current, state: 'idle', sequence: current.sequence + 1 }
    await vi.advanceTimersByTimeAsync(30000)
    expect(data[key].state).toBe('idle')
    stream.dispatchEvent(new Event('catalog'))
    expect(catalog).toHaveBeenCalledTimes(1)
    stream.onerror()
    expect(data[key].state).toBe('unknown')
    current = { ...current, state: 'stopped', instance: 'second', sequence: 1 }
    stream.onopen()
    expect(catalog).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1)
    expect(data[key].state).toBe('stopped')
    stream.onmessage({ data: JSON.stringify({ ...current, instance: 'first', sequence: 50, state: 'thinking' }) })
    expect(data[key].state).toBe('stopped')
    current = { ...current, state: 'recovering', sequence: 2 }
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(1)
    expect(data[key].state).toBe('recovering')
  } finally {
    close()
    vi.useRealTimers()
    vi.unstubAllGlobals()
  }
})
