import type { Session, Login, AccessWorkspace } from '../api'

export type Choice = { key: string; label: string; detail: string }
export const identity = (s: Session) => JSON.stringify([s.Issuer, s.ID])

type Viewer = Session & Pick<Login, 'Email' | 'EmailVerified'>

export function userLabels(rows: AccessWorkspace[], session: Viewer, profiles: { user: Session; email: string }[] = []) {
  const emails = new Map<string, string>()
  if (session.EmailVerified && session.Email) emails.set(identity(session), session.Email)
  for (const row of rows) if (row.owner_email) emails.set(identity(row.owner), row.owner_email)
  for (const { user, email } of profiles) emails.set(identity(user), email)
  const counts = new Map<string, number>()
  for (const email of emails.values()) {
    const key = email.toLowerCase()
    counts.set(key, (counts.get(key) ?? 0) + 1)
  }
  return (user: Session) => {
    const email = emails.get(identity(user))
    if (!email) return `No verified email · ${user.ID}`
    return counts.get(email.toLowerCase()) === 1 ? email : `${email} · ${user.Issuer} · ${user.ID}`
  }
}

export function accessOptions(rows: AccessWorkspace[], session: Viewer, agentKey: string) {
  const label = userLabels(rows, session)
  const owners = new Map<string, { user: Session; workspaces: string[] }>()
  const agents = rows.flatMap(({ id, owner, agents }) => {
    const key = identity(owner)
    const record = owners.get(key) ?? { user: owner, workspaces: [] }
    record.workspaces.push(id)
    owners.set(key, record)
    return agents.map(a => ({
      key: JSON.stringify([id, a.agent_id]), label: a.name || a.agent_id,
      detail: id + ' / ' + a.agent_id, owner: key,
    }))
  })
  const me = identity(session)
  if (!owners.has(me)) owners.set(me, { user: { ID: session.ID, Issuer: session.Issuer }, workspaces: [] })
  const owner = agents.find(a => a.key === agentKey)?.owner
  const users = [...owners].filter(([key]) => !agentKey || key === owner).map(([key, { user, workspaces }]) => ({
    key, user, label: (key === me ? 'You · ' : '') + label(user),
    detail: [...workspaces, user.Issuer].join(' · '),
  }))
  return { users, agents }
}

export function matching(options: Choice[], query: string) {
  const term = query.trim().toLowerCase()
  return options.filter(o => (o.label + ' ' + o.detail).toLowerCase().includes(term))
}

export async function allPages<T>(load: (after: string, signal: AbortSignal) => Promise<{ items: T[]; next?: string }>, signal: AbortSignal) {
  const items: T[] = []
  let after = ''
  do {
    const page = await load(after, signal)
    items.push(...page.items)
    if (page.next && page.next <= after) throw new Error('Invalid directory cursor.')
    after = page.next ?? ''
  } while (after && !signal.aborted)
  return items
}
