export type Totals = {
  calls: number; input_tokens: number; output_tokens: number; total_tokens: number
  cached_tokens: number; reasoning_tokens: number; retries: number; missing: number
  missing_cache: number; missing_reasoning: number; compaction_calls: number; failed: number
}
export function usagePath(workspace?: string, agent?: string) {
  return '/v1' + (workspace ? '/workspaces/' + encodeURIComponent(workspace) : '') +
    (agent ? '/agents/' + encodeURIComponent(agent) : '')
}
export function day(offset = 0, now = Date.now()) {
  return new Date(now + 8 * 3600000 - offset * 86400000).toISOString().slice(0, 10)
}
export function cacheRate(t: Pick<Totals, 'input_tokens' | 'cached_tokens' | 'missing_cache'>) {
  return t.input_tokens && !t.missing_cache ? (100 * t.cached_tokens / t.input_tokens).toFixed(1) + '%' : '—'
}
