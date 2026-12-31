import { renderToStaticMarkup } from 'react-dom/server'
import { expect, test } from 'vitest'
import { Overview } from './UsageDashboard'
import type { Totals } from './usageReport'

const empty: Totals = {
  calls: 0, input_tokens: 0, output_tokens: 0, total_tokens: 0, cached_tokens: 0,
  reasoning_tokens: 0, retries: 0, missing: 0, missing_cache: 0, missing_reasoning: 0,
  compaction_calls: 0, failed: 0,
}

test('empty reports do not fabricate activity or cache hits', () => {
  const html = renderToStaticMarkup(<Overview data={{ ...empty, today: empty, lifetime: empty }} />)
  expect(html).toContain('No usage for this period')
  expect(html).not.toContain('NaN')
  expect(html).not.toContain('0.0%')
})

test('active days are chronological, shares use period totals and incomplete cache data is flagged', () => {
  const totals = { ...empty, input_tokens: 100, total_tokens: 100, calls: 2, missing_cache: 1 }
  const html = renderToStaticMarkup(<Overview data={{ ...totals, today: empty, lifetime: totals,
    days: { '2026-01-03': totals, '2026-01-02': empty },
    agents: { smaller: { ...totals, total_tokens: 10 }, larger: { ...totals, total_tokens: 90 } },
  }} />)
  expect(html.indexOf('2026-01-02')).toBeLessThan(html.indexOf('2026-01-03'))
  expect(html.indexOf('larger')).toBeLessThan(html.indexOf('smaller'))
  expect(html).toContain('90.0%')
  expect(html).toContain('Missing reports')
  expect(html).toContain('Cached 0 (—)')
})
