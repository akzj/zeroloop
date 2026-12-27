import { expect, it } from 'vitest'
import { active, groupExecutors } from './executorAccess'

const dev = { executor_id: 'dev', executor_name: 'Local', policy_revision: 1, operation: 'shell', online: false, enabled: true }
const prod = { ...dev, executor_id: 'api-01', environment: 'Production', purpose: 'Orders API', expires_at: '2026-01-01T12:00:00Z' }
const expiry = Date.parse(prod.expires_at)

it('does not treat a legacy permission as Shell access', () => {
  const permissions = [prod, { ...prod, operation: 'task', expires_at: undefined }, dev]
  expect(groupExecutors(permissions, expiry)).toHaveLength(2)
  expect(groupExecutors(permissions, expiry).filter(g => g.authorized)).toEqual([{ entries: [dev], authorized: true }])
  expect(active(prod, expiry - 1)).toBe(true)
  expect(active(prod, expiry)).toBe(false)
  expect(active(dev, expiry)).toBe(true)
})

it('sorts authorized machines first and searches environment, purpose and ID', () => {
  expect(groupExecutors([prod, dev], expiry)[0].entries).toEqual([dev])
  for (const q of ['PRODUCTION', 'orders', 'api-01']) {
    expect(groupExecutors([prod, dev], expiry, q)).toEqual([{ entries: [prod], authorized: false }])
  }
})

it('removes the machine when user access ends even if the Agent was enabled', () => {
  const scoped = { ...dev, user_expires_at: prod.expires_at }
  expect(groupExecutors([scoped], expiry - 1)).toHaveLength(1)
  expect(groupExecutors([scoped], expiry)).toEqual([])
})
