import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import { ExecutorRows } from './AgentTreeItem'

const dev = { executor_id: 'mac', executor_name: 'Dev machine', operation: 'shell', enabled: true, online: true, policy_revision: 1 }
const expired = { ...dev, executor_id: 'prod', executor_name: 'Production', expires_at: '2026-06-01T00:00:00Z' }
const now = Date.parse(expired.expires_at)

it('renders each authorized machine once and distinguishes online and offline', () => {
  const html = renderToStaticMarkup(<ExecutorRows agent="agent" now={now} permissions={[
    dev, { ...dev, operation: 'task' }, { ...dev, executor_id: 'test', executor_name: 'Testing', online: false }, expired,
  ]} />)
  expect(html.match(/>Dev machine</g)).toHaveLength(1)
  expect(html).toContain('shell, task')
  expect(html).toContain('>Online<')
  expect(html).toContain('>Testing<')
  expect(html).toContain('>Offline<')
  expect(html).not.toContain('Production')
})

it('does not render a branch when all access is expired or revoked', () => {
  expect(renderToStaticMarkup(<ExecutorRows agent="agent" now={now} permissions={[expired, { ...dev, enabled: false }]} />)).toBe('')
})
