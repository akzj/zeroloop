import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { expect, it } from 'vitest'
import type { RuntimeStatus } from '../api'
import { AppShell } from '../layout/AppShell'
import { Snapshot } from './Status'

const sample: RuntimeStatus = {
  center_id: 'west',
  center: {
    stream_online: false, stream_connections: 2, events_received: 31, executor_connections: 3,
    worker_relays: 1, chat_streams: 2, active_dispatches: 0,
  },
  node_checks: { batches: 5, max_us: 12000, invalid_disconnects: 0, unavailable_disconnects: 2 },
  event_bus: { published: 40, subscribers: 2, dropped: 1 },
  store_rpc: {
    'next-inbox': { calls: 100, errors: 0, not_found: 90, total_us: 123400, max_us: 5678 },
    'node-bindings': { calls: 2, errors: 1, not_found: 0, total_us: 400, max_us: 300 },
  },
}

it('distinguishes stream failure, queue drops and RPC errors', () => {
  const html = renderToStaticMarkup(<Snapshot data={sample} />)
  expect(html).toContain('Center · west')
  expect(html).toContain('Stream offline')
  expect(html).toContain('queue filled')
  expect(html.indexOf('node-bindings')).toBeLessThan(html.indexOf('next-inbox'))
  expect(html).toContain('1.234')
  expect(html).toContain('5.678')
})

it('handles a fresh process', () => {
  const html = renderToStaticMarkup(<Snapshot data={{ ...sample, store_rpc: {},
    center: { ...sample.center, stream_online: true },
    event_bus: { ...sample.event_bus!, dropped: 0 },
  }} />)
  expect(html).toContain('Stream connected')
  expect(html).not.toContain('queue filled')
  expect(html).toContain('No calls recorded')
})

it('limits management navigation to administrators', () => {
  for (const admin of [false, true]) {
    const html = renderToStaticMarkup(<MemoryRouter>
      <AppShell session={{ ID: 'a', Issuer: 'idp', admin }} />
    </MemoryRouter>)
    for (const name of ['status', 'alerts', 'admin']) {
      expect(html.includes('href="/app/' + name + '"')).toBe(admin)
    }
  }
})

it('keeps local telemetry when Store metrics are unavailable', () => {
  const html = renderToStaticMarkup(<Snapshot data={{ ...sample, event_bus: null }} />)
  expect(html).toContain('Event bus metrics unavailable')
  expect(html).toContain('12.000 ms')
  expect(html).toContain('node-bindings')
})
