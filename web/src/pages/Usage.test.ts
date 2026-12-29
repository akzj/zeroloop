import { expect, test } from 'vitest'
import { cacheRate, day, usagePath } from './usageReport'

test('usage scope and UTC+8 midnight', () => {
  expect(usagePath('ws','a')).toBe('/v1/workspaces/ws/agents/a')
  expect(day(0, Date.parse('2026-01-01T16:00:00Z'))).toBe('2026-01-02')
  expect(cacheRate({input_tokens:100,cached_tokens:80,missing_cache:1})).toBe('—')
  expect(cacheRate({input_tokens:100,cached_tokens:80,missing_cache:0})).toBe('80.0%')
})
