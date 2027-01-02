import { deleteProfile, deepSeekOptions } from './useProfiles'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { createAgent, editAgent } from '../api'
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
  await createAgent('ws', 'bot', 'mine-1')
  await createAgent('ws', 'bot')
  expect(send.mock.calls.map(([, init]) => JSON.parse(String(init.body)))).toEqual([
    { name: 'bot', llm_profile_id: 'mine-1' }, { name: 'bot' },
  ])
})

it('explains disabled profiles and only shows key inputs when enabled', () => {
  const html = renderToStaticMarkup(<ProfileSettings profiles={{ ...profiles, data: { ...profiles.data, enabled: false } }} />)
  expect(html).toContain('disabled on this server')
  expect(html).not.toContain('type="password"')
  expect(renderToStaticMarkup(<ProfileSettings profiles={profiles} />)).toContain('type="password"')
})

it('allows manual IDs and shows custom profiles outside the server catalog', () => {
  const custom = { id: 'team', model: 'org/model:v2', base_url: 'https://proxy.example/v1', wire_api: 'chat' as const }
  const state = { ...profiles, selected: custom.id, data: { ...profiles.data, profiles: [custom] } }
  const settings = renderToStaticMarkup(<ProfileSettings profiles={state} />)
  expect(settings).toContain('name="base_url"')
  expect(settings).toMatch(/<input[^>]+name="model"/)
  expect(settings).toContain('https://proxy.example/v1')
  expect(settings).toContain('Replace key')
  expect(settings).toContain('Delete team')
  expect(renderToStaticMarkup(<ProfileSelect profiles={state} />)).toMatch(/<option value="team" selected="">team · org\/model:v2/)
})

it('copies preset fields into editable inputs without a preset selector', () => {
  const template = { model: models[0], base_url: 'https://server.example/v1', wire_api: 'responses' as const,
    context_window: 272000, auto_compact_limit: 244800, reasoning_effort: 'medium' }
  const html = renderToStaticMarkup(<ProfileSettings profiles={{ ...profiles, data: { ...profiles.data, templates: [template] } }} />)
  expect(html).toContain('Quick fill')
  expect(html).not.toContain('name="preset"')
  expect(html).toContain('value="https://server.example/v1"')
  expect(html).toContain('value="272000"')
  expect(html).toContain('value="244800"')
  expect(html).toContain('selected="">medium')
  expect(html).not.toContain('readOnly')
})

it('marks profiles whose preset endpoint or protocol changed as unavailable', () => {
  const template = { model: models[0], base_url: 'https://server.example/v1', wire_api: 'responses' as const }
  const moved = { id: 'moved', model: 'org/alias', preset: models[0], base_url: 'https://old.example/v1', wire_api: 'responses' as const }
  const state = { ...profiles, selected: moved.id, data: { ...profiles.data, templates: [template], profiles: [moved] } }
  expect(renderToStaticMarkup(<ProfileSettings profiles={state} />)).toContain('Unavailable')
  expect(renderToStaticMarkup(<MemoryRouter><ProfileSelect profiles={state} /></MemoryRouter>)).toMatch(/<option value="moved" disabled=""/)
})

it('keeps DeepSeek options scoped to Messages and preserves zero temperature', () => {
  const template = { model: 'deepseek-flash', base_url: 'https://ds.example/anthropic', wire_api: 'messages' as const,
    deepseek: { temperature: 0, max_tokens: 8192 } }
  const html = renderToStaticMarkup(<ProfileSettings profiles={{ ...profiles, data: { ...profiles.data, templates: [template] } }} />)
  expect(html).toContain('Image input')
  expect(html).toContain('Auto (on)')
  expect(html).toContain('value="8192"')
  expect(html).toContain('https://ds.example/anthropic/v1/messages')
  const fields = new FormData()
  fields.set('wire_api', 'messages')
  fields.set('temperature', '0')
  fields.set('harness_headers', 'false')
  fields.set('stop_sequences', 'a\nb')
  expect(deepSeekOptions(fields)).toMatchObject({ temperature: 0, harness_headers: false, stop_sequences: ['a', 'b'] })
  fields.set('wire_api', 'responses')
  expect(deepSeekOptions(fields)).toBeUndefined()
})

it('creates a branch using only the source reference and model binding', async () => {
  const send = vi.fn(async (_url: string, _init: RequestInit) => Response.json({}))
  vi.stubGlobal('fetch', send)
  const branch = { agent_id: 'original', message_id: 'answer' }
  await createAgent('ws', 'fork', 'mine', branch)
  const [url, init] = send.mock.calls[0]
  expect(url).toBe('/v1/workspaces/ws/agents')
  expect(JSON.parse(String(init.body))).toEqual({ name: 'fork', llm_profile_id: 'mine', branch })
})

it('changes bindings by reference and deletes only the requested profile', async () => {
  const send = vi.fn(async (_url: string, _options: RequestInit) => Response.json({}))
  vi.stubGlobal('fetch', send)
  await editAgent({ workspace_id: 'ws', agent_id: 'a', name: 'bot', binding_version: 2, created_at: '' }, 'new', 'mine-1', 'alias', 'https://proxy.example/v1')
  await deleteProfile('mine:2')
  expect(send.mock.calls.map(([url, init]) => [url, init.method, JSON.parse(String(init.body))])).toEqual([
    ['/v1/workspaces/ws/agents/a', 'PATCH', { name: 'new', previous_name: 'bot', binding_version: 2, llm_profile_id: 'mine-1', expected_model: 'alias', expected_endpoint: 'https://proxy.example/v1' }],
    ['/v1/llm-profiles/mine%3A2', 'DELETE', {}],
  ])
})

it('only opts into collaboration explicitly and can revoke without changing model', async () => {
  const send = vi.fn(async (_url: string, _init: RequestInit) => Response.json({}))
  vi.stubGlobal('fetch', send)
  await createAgent('ws', 'solo', 'main')
  await createAgent('ws', 'lead', 'main', undefined, { child_profile_id: 'flash', share_executors: false })
  await editAgent({ workspace_id: 'ws', agent_id: 'lead', name: 'lead', created_at: '', binding_version: 2, child_profile_id: 'flash' },
    'lead', 'main', 'model', undefined, { child_profile_id: '', share_executors: false })
  const [solo, lead, revoked] = send.mock.calls.map(([, init]) => JSON.parse(String(init.body)))
  expect(solo).not.toHaveProperty('child_profile_id')
  expect(lead).toMatchObject({ child_profile_id: 'flash', share_executors: false })
  expect(revoked).toMatchObject({ child_profile_id: '', share_executors: false, binding_version: 2 })
})
