import type { AgentExecutorPermission } from '../api'

export function active(permission: AgentExecutorPermission, now: number) {
  return permission.enabled && (!permission.expires_at || Date.parse(permission.expires_at) > now)
}

export function groupExecutors(permissions: AgentExecutorPermission[], now: number, search = '') {
  const groups = new Map<string, AgentExecutorPermission[]>()
  const query = search.trim().toLowerCase()
  for (const p of permissions) {
    if (p.operation !== 'shell' || (p.user_expires_at && Date.parse(p.user_expires_at) <= now)) continue
    if (query && ![p.executor_id, p.executor_name, p.environment, p.purpose].join(' ').toLowerCase().includes(query)) continue
    const group = groups.get(p.executor_id) ?? []
    group.push(p)
    groups.set(p.executor_id, group)
  }
  return Array.from(groups.values(), entries => ({
    entries, authorized: entries.some(entry => active(entry, now)),
  })).sort((a, b) => Number(b.authorized) - Number(a.authorized))
}
