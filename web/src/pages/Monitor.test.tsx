import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Outlet, Route, Routes } from 'react-router-dom'
import { expect, it } from 'vitest'
import { agentStateKey } from '../layout/useAgentStates'
import { Monitor } from './Monitor'

function render(last?: string) {
  const context = {
    rows: [{ workspace: { id: 'ws' }, agents: [
      { workspace_id: 'ws', agent_id: 'a', name: 'lead', child_profile_id: 'ds' },
      { workspace_id: 'ws', agent_id: 'b', name: 'review', parent_agent_id: 'a',
        system_skill: { name: 'implementation', version: '3', changes: 'Direct supervision', text: 'Test instructions' } },
      { workspace_id: 'ws', agent_id: 'c', name: 'hidden-agent', lifecycle: 'archived' },
    ] }],
    snapshots: { [agentStateKey('ws', 'b')]: { state: 'failed', can_resume: true, failure_code: 'provider_error', last_skill: last } },
  }
  return renderToStaticMarkup(<MemoryRouter><Routes><Route element={<Outlet context={context} />}>
    <Route index element={<Monitor />} />
  </Route></Routes></MemoryRouter>)
}

it('shows active agents across the hierarchy with actionable state and chat entry', () => {
  const html = render()
  expect(html).toContain('lead / Sub-agent')
  expect(html).toContain('/app/workspaces/ws/agents/b')
  expect(html).toContain('provider_error')
  expect(html).toContain('Resume')
  expect(html).toContain('unknown')
  expect(html).not.toContain('hidden-agent')
})

it('distinguishes current definitions from the last release seen on the Worker', () => {
  const html = render('implementation v2')
  for (const text of ['implementation v3', 'implementation v2', 'Direct supervision', 'Test instructions', 'configuration differs']) {
    expect(html).toContain(text)
  }
  expect(render('implementation v3')).not.toContain('configuration differs')
  expect(render()).toContain('No skill confirmed')
})
