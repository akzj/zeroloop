import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import { Machine } from './Enrollment'

const row = {
  ID: 'req1', Name: 'build-server', Node: 'exec-one', Command: 'curl -fsSL https://example.org/zeroloop/v1/req1/install.sh | sh',
  Expires: '2030-01-01T00:00:00Z', Selected: '', Issued: false, Fingerprints: null,
}

it('shows the install command, then a verification button only for submitted fingerprints', () => {
  const waiting = renderToStaticMarkup(<Machine row={row} disabled={false} approve={() => {}} />)
  expect(waiting).toContain(row.Command)
  expect(waiting).not.toContain('Verify fingerprint')
  const pending = renderToStaticMarkup(<Machine row={{ ...row, Fingerprints: ['fp1', 'fp2'] }} disabled={false} approve={() => {}} />)
  expect(pending.match(/Verify fingerprint/g)).toHaveLength(2)
  const issued = renderToStaticMarkup(<Machine row={{ ...row, Issued: true }} disabled={false} approve={() => {}} />)
  expect(issued).toContain('Certificate issued')
  expect(issued).not.toContain(row.Command)
})
