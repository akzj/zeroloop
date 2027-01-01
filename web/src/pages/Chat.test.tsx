import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, Outlet, Route, Routes } from 'react-router-dom'
import { expect, it } from 'vitest'
import { agentStateKey, type AgentState } from '../layout/useAgentStates'
import { Chat } from './Chat'
import { chatAction } from './chatAction'

function renderChat(state?: AgentState, lifecycle?: string) {
  const context = {
    rows: lifecycle ? [{ workspace: { id: 'ws' }, agents: [{ workspace_id: 'ws', agent_id: 'active', name: 'bot', lifecycle }] }] : [],
    events: { transcript: { messages: [] } },
    agentStates: {
      [agentStateKey('ws', 'active')]: state,
      [agentStateKey('ws', 'other')]: 'compacting',
    },
  }
  return renderToStaticMarkup(
    <MemoryRouter initialEntries={['/ws/active']}>
      <Routes>
        <Route element={<Outlet context={context} />}>
          <Route path="/:ws/:agent" element={<Chat />} />
        </Route>
      </Routes>
    </MemoryRouter>,
  )
}

it('shows the compaction notice only for the current agent while compacting', () => {
  const notice = 'Compacting context · This can take a few minutes'
  const html = renderChat('compacting')
  expect(html).toContain('role="status"')
  expect(html).toContain(notice)
  for (const state of ['thinking', 'responding', 'executing', 'idle', 'stopped', undefined] as const) {
    expect(renderChat(state)).not.toContain(notice)
  }
})

it('keeps /compact out of normal messages and rejects arguments and attachments', () => {
  expect(chatAction('  /compact\n', 0)).toBe('compact')
  expect(chatAction('/compact', 1)).toBe('invalid')
  expect(chatAction('/compact now', 0)).toBe('invalid')
  expect(chatAction('/compact\nmore', 0)).toBe('invalid')
  expect(chatAction('Explain /compact', 0)).toBe('message')
  expect(chatAction('/compactly', 0)).toBe('message')
})

it('routes lifecycle commands locally without arguments or files', () => {
  for (const cmd of ['stop', 'resume', 'status']) {
    expect(chatAction(' /' + cmd + ' ', 0)).toBe(cmd)
    expect(chatAction('/' + cmd, 1)).toBe('invalid')
    expect(chatAction('/' + cmd + ' now', 0)).toBe('invalid')
    expect(chatAction('/' + cmd + 'x', 0)).toBe('message')
  }
})

it('keeps archived conversations read-only even with stale running observations', () => {
  for (const lifecycle of ['archiving', 'archived', 'restoring']) {
    const html = renderChat('thinking', lifecycle)
    expect(html).toContain('Read-only')
    expect(html).toContain(lifecycle === 'archived' ? 'Unarchive' : 'Waiting for Worker')
    for (const control of ['Edit agent', '<textarea', 'Executor access', 'Stop &amp;', 'Send encrypted', '>Resume<']) {
      expect(html).not.toContain(control)
    }
  }
  expect(renderChat('idle', 'active')).toContain('Archive')
  expect(renderChat('failed', 'active')).toContain('Edit agent')
})
