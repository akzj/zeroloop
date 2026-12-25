import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import { JobResult } from './Jobs'

it.each(['pending', 'claimed', 'accepted', 'result_unknown', 'cancelled'])(
  'does not present an exit code or final logs for %s', state => {
    const result = { exit_code: 0, logs_ref: 'logs' }
    expect(renderToStaticMarkup(<JobResult state={state} result={result} />)).toBe('')
  },
)

it.each([0, 1])('shows committed exit code %i and logs', exit_code => {
  const result = { exit_code, logs_ref: 'final-logs' }
  const html = renderToStaticMarkup(<JobResult state="finished" result={result} />)
  expect(html).toContain(`<dd>${exit_code}</dd>`)
  expect(html).toContain('final-logs')
})
