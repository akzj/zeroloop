import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { createAgent } from '../api'
import { ProfileSelect, ProfileSettings } from './LLMProfiles'

const models = ['gpt-6.3-astra', 'deepseek-v4.1-flash']
const profiles = {
  data: { enabled: true, models, profiles: models.map((model, i) => ({ id: `mine-${i}`, model })) },
  setData: vi.fn(), selected: 'mine-1', select: vi.fn(), error: false, ready: true,
}

afterEach(() => vi.unstubAllGlobals())

it('selects by personal profile ID and keeps legacy mode compatible', () => {
  const html = renderToStaticMarkup(<ProfileSelect profiles={profiles} />)
  expect(html).toContain('gpt-6.3-astra')
  expect(html).toContain('deepseek-v4.1-flash')
  expect(html).toMatch(/value="mine-1" selected/)
  expect(renderToStaticMarkup(<ProfileSelect profiles={{ ...profiles, data: { ...profiles.data, enabled: false } }} />)).toBe('')
  expect(renderToStaticMarkup(<MemoryRouter><ProfileSelect profiles={{ ...profiles, data: { ...profiles.data, profiles: [] } }} /></MemoryRouter>)).toContain('/app/profile')
})

it('sends only a binding reference when creating a profiled agent', async () => {
  const send = vi.fn(async (_url: string, _options: RequestInit) => Response.json({}))
  vi.stubGlobal('fetch', send)
  await createAgent('ws', 'a', 'bot', 'mine-1')
  await createAgent('ws', 'b', 'bot')
  expect(send.mock.calls.map(([, init]) => JSON.parse(String(init.body)))).toEqual([
    { id: 'a', name: 'bot', llm_profile_id: 'mine-1' }, { id: 'b', name: 'bot' },
  ])
})

it('explains disabled profiles and only shows key inputs when enabled', () => {
  const html = renderToStaticMarkup(<ProfileSettings profiles={{ ...profiles, data: { ...profiles.data, enabled: false } }} />)
  expect(html).toContain('disabled on this server')
  expect(html).not.toContain('type="password"')
  expect(renderToStaticMarkup(<ProfileSettings profiles={profiles} />)).toContain('type="password"')
})
