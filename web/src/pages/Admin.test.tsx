import { MemoryRouter } from 'react-router-dom'
import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import { Admin } from './Admin'

it('grants an Executor to a user without an Agent selection', () => {
  const html = renderToStaticMarkup(<MemoryRouter><Admin session={{ Issuer: 'https://idp.fixture', ID: 'me', admin: true }} /></MemoryRouter>)
  expect(html.match(/role="combobox"/g)).toHaveLength(2)
  expect(html).toContain('Select machine')
  expect(html).toContain('Search by email')
  expect(html).toContain('Access duration')
  expect(html).toContain('href="/app/admin/enrollment"')
  expect(html).not.toMatch(/agent/i)
})
