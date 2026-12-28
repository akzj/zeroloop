import type { AgentExecutorPermission } from '../api'

export function active(permission: AgentExecutorPermission, now: number) {
  return permission.enabled && (!permission.expires_at || Date.parse(permission.expires_at) > now)
}

export function groupExecutors(permissions: AgentExecutorPermission[], now: number) {
  const groups = new Map<string, AgentExecutorPermission[]>()
  for (const p of permissions) {
    if (p.operation !== 'shell' || (p.user_expires_at && Date.parse(p.user_expires_at) <= now)) continue
    const group = groups.get(p.executor_id) ?? []
    group.push(p)
    groups.set(p.executor_id, group)
  }
  return Array.from(groups.values(), entries => ({
    entries, authorized: entries.some(entry => active(entry, now)),
  })).sort((a, b) => Number(b.authorized) - Number(a.authorized))
}

export const emptyFilters = { search: '', access: '', connection: '', environment: '' }

export function filterExecutors(groups: ReturnType<typeof groupExecutors>, filters: typeof emptyFilters) {
  const terms = filters.search.toLowerCase().split(/\s+/).filter(Boolean)
  return groups.filter(({ entries: [p], authorized }) => {
    if (filters.access && filters.access !== (authorized ? 'authorized' : 'ungranted')) return false
    if (filters.connection && filters.connection !== (p.online ? 'online' : 'offline')) return false
    if (filters.environment && filters.environment !== (p.environment ? `env:${p.environment}` : 'unspecified')) return false
    const text = [p.executor_id, p.executor_name, p.environment, p.purpose].join(' ').toLowerCase()
    return terms.every(term => text.includes(term))
  })
}
