import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { checkViewerLogin, restoreViewerChat } from './viewerLogin'

const viewer = 'https://viewer.fixture'
const chat = '/app/workspaces/team/agents/bot'
const check = (canLeave = true) => checkViewerLogin(viewer, new AbortController().signal, () => canLeave)

beforeEach(() => {
  const store = new Map<string, string>()
  vi.stubGlobal('sessionStorage', {
    getItem: (key: string) => store.get(key),
    setItem: (key: string, value: string) => store.set(key, value),
    removeItem: (key: string) => store.delete(key),
  })
  vi.stubGlobal('location', { origin: 'https://ui.fixture', pathname: chat, search: '', hash: '', replace: vi.fn() })
  vi.stubGlobal('history', { replaceState: vi.fn() })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ status: 401 }))
})
afterEach(() => { vi.unstubAllGlobals() })

it('returns to the chat once without leaking the path or looping on a second 401', async () => {
  await check()
  expect(location.replace).toHaveBeenCalledWith(`${viewer}/auth/silent?origin=https%3A%2F%2Fui.fixture`)
  Object.assign(location, { pathname: '/app', hash: '#viewer-login' })
  restoreViewerChat()
  expect(history.replaceState).toHaveBeenCalledWith(null, '', chat)
  await check()
  expect(location.replace).toHaveBeenCalledTimes(1)
  restoreViewerChat()
  expect(history.replaceState).toHaveBeenLastCalledWith(null, '', '/app')
})

it('does not navigate away during composition or when already signed in', async () => {
  await check(false)
  vi.mocked(fetch).mockResolvedValueOnce(new Response(null, { status: 204 }))
  await check()
  expect(location.replace).not.toHaveBeenCalled()
})

it('does not restore an external URL', async () => {
  location.pathname = '//other.fixture' + chat
  await check()
  Object.assign(location, { pathname: '/app', hash: '#viewer-login' })
  restoreViewerChat()
  expect(history.replaceState).toHaveBeenCalledWith(null, '', '/app')
})
