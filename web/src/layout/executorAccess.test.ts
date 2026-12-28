import { expect, it } from 'vitest'
import { active, emptyFilters, filterExecutors, groupExecutors } from './executorAccess'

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
    expect(filterExecutors(groupExecutors([prod, dev], expiry), { ...emptyFilters, search: q })).toEqual([{ entries: [prod], authorized: false }])
  }
})

it('removes the machine when user access ends even if the Agent was enabled', () => {
  const scoped = { ...dev, user_expires_at: prod.expires_at }
  expect(groupExecutors([scoped], expiry - 1)).toHaveLength(1)
  expect(groupExecutors([scoped], expiry)).toEqual([])
})

it('combines connection, authorization, environment and multiple search terms', () => {
  const groups = groupExecutors([{ ...prod, online: true }, dev], expiry)
  const filters = { access: 'ungranted', connection: 'online', environment: 'env:Production', search: ' Orders   API-01 ' }
  expect(filterExecutors(groups, filters)).toEqual([groups[1]])
  for (const change of [{ access: 'authorized' }, { connection: 'offline' }, { environment: 'unspecified' }, { search: 'missing' }]) {
    expect(filterExecutors(groups, { ...filters, ...change })).toEqual([])
  }
  expect(filterExecutors(groups, emptyFilters)).toEqual(groups)
})

it('includes missing environments without confusing them with named environments', () => {
  const groups = groupExecutors([dev, { ...prod, environment: 'unspecified' }], expiry)
  expect(filterExecutors(groups, { ...emptyFilters, environment: 'unspecified', access: 'authorized' })).toEqual([groups[0]])
  expect(filterExecutors(groups, { ...emptyFilters, environment: 'env:unspecified' })).toEqual([groups[1]])
})
