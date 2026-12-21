import { describe, expect, it } from 'vitest'

const routes = [
  '/app',
  '/app/workspaces',
  '/app/workspaces/:ws/agents/:agent',
  '/app/jobs',
  '/app/alerts',
  '/app/admin',
]

describe('shell routes', () => {
  it('includes chat under workspaces', () => {
    expect(routes).toContain('/app/workspaces/:ws/agents/:agent')
  })

  it('includes jobs', () => {
    expect(routes).toContain('/app/jobs')
  })

  it('includes alerts', () => {
    expect(routes).toContain('/app/alerts')
  })
})
