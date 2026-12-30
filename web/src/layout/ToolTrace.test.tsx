import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import type { ToolCall } from '../api'
import { ToolTrace } from './ToolTrace'

const call: ToolCall = { id: '1', name: 'read_file', state: 'completed', at: '2026-12-31T00:00:00Z' }

it('uses a native collapsed disclosure with millisecond precision and independent job spans', () => {
  const html = renderToStaticMarkup(<ToolTrace call={{ ...call,
    trace: { model: 2_000_000_000, tool: 11_501_000, read: { count: 2, total: 6_000_000, out: 1_000_000, server: 3_000_000, back: 2_000_000 } },
    job_trace: { executor: { execute: 987_000, upload: { count: 1, total: 400_000, store: 160_000 } } },
  }} />)
  expect(html).toContain('<details')
  expect(html).not.toContain(' open=')
  expect(html).toContain('2.000s')
  expect(html).toContain('0.012s')
  expect(html).toContain('0.001s')
  expect(html).toContain('&lt;0.001s')
  expect(html).toContain('Center ↔ Store')
  expect(html).toContain('× 2')
  expect(html).toContain('Center → Worker')
  expect(html).toContain('Executor · run')
})

it('leaves legacy history intact and never invents missing hops', () => {
  expect(renderToStaticMarkup(<ToolTrace call={call} />)).toBe('')
  const html = renderToStaticMarkup(<ToolTrace call={{ ...call, trace: { control: { total: 9_000_000, count: 1 } } }} />)
  expect(html).toContain('0.009s')
  expect(html).not.toContain('Worker → Center')
  expect(html).not.toContain('Executor · run')
})
