import { expect, it } from 'vitest'
import { accessOptions, allPages, identity, matching } from './accessOptions'

const owner = { Issuer: 'https://one.example', ID: 'sam' }
const other = { Issuer: 'https://two.example', ID: 'sam' }
const rows = [
  { id: 'engineering', owner },
  { id: 'tools', owner },
  { id: 'release', owner: other },
]

it('deduplicates owners across workspaces while keeping issuers distinct', () => {
  const users = accessOptions(rows, owner)
  expect(users.map(u => u.key)).toEqual([identity(owner), identity(other)])
  expect(matching(users, ' Tools ')[0].user).toEqual(owner)
  expect(matching(users, 'two.example')).toHaveLength(1)
})

it('offers the current user without passing session flags to policy changes', () => {
  const login = { ...owner, admin: true }
  expect(accessOptions([], login)[0].user).toEqual(owner)
})

it('includes later directory pages and rejects a repeated cursor', async () => {
  const signal = new AbortController().signal
  const result = await allPages(async after => after ? { items: [2] } : { items: [1], next: 'a' }, signal)
  expect(result).toEqual([1, 2])
  await expect(allPages(async () => ({ items: [], next: 'a' }), signal)).rejects.toThrow('cursor')
})

it('searches verified emails without changing the authorization subject', () => {
  const login = { ...owner, Email: 'dev@example.org', EmailVerified: true, admin: true }
  const users = accessOptions([{ ...rows[2], owner_email: 'sam@example.org' }], login)
  expect(matching(users, 'SAM@')[0]).toMatchObject({ label: 'sam@example.org', user: other })
  expect(matching(users, 'dev@')[0].user).toEqual(owner)
  expect(accessOptions([], { ...login, EmailVerified: false })[0].label).not.toContain(login.Email)
})

it('distinguishes accounts with the same email', () => {
  const entries = rows.map(row => ({ ...row, owner_email: 'same@example.org' }))
  const users = accessOptions(entries, owner)
  expect(users[0].label).toContain(owner.Issuer)
  expect(users[1].label).toContain(other.Issuer)
})
