import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import type { AgentSnapshot } from '../api'
import { AgentRunActions } from './AgentMenu'

function actions(state: AgentSnapshot['state'], flags: Partial<AgentSnapshot>, busy = false) {
  const snapshot = { workspace_id: 'ws', agent_id: 'bot', revision: 1, pending: 0, deliveries: 0,
    can_stop: false, can_resume: false, can_compact: false, state, ...flags }
  return renderToStaticMarkup(<AgentRunActions snapshot={snapshot} busy={busy} run={() => {}} />)
}

it('offers only applicable actions for the selected agent', () => {
  const live = actions('thinking', { can_stop: true, can_compact: true })
  expect(live).toContain('Stop')
  expect(live).toContain('Compact context')
  expect(live).not.toContain('Resume')
  const paused = actions('stopped', { can_resume: true })
  expect(paused).toContain('Resume')
  expect(paused).not.toContain('Stop')
  expect(actions('recovering', { can_resume: true })).toContain('Retry now')
  expect(actions('failed', { can_resume: true }, true)).toContain('disabled')
})

it('ignores stale permissions while the worker state is unconfirmed', () => {
  for (const state of ['unknown', 'offline'] as const) {
    expect(actions(state, { can_stop: true, can_resume: true, can_compact: true })).toBe('')
  }
})
