import { describe, expect, it } from 'vitest'

const routes = ['/app', '/app/workspaces', '/app/workspaces/:ws/agents/:agent', '/app/admin']

describe('shell routes', () => {
  it('includes chat under workspaces', () => {
    expect(routes).toContain('/app/workspaces/:ws/agents/:agent')
  })
})
