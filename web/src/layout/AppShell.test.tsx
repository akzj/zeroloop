import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { expect, it } from 'vitest'
import { AppShell } from './AppShell'

it.each([false, true])('keeps Workspaces without a Jobs tab (admin=%s)', admin => {
  const html = renderToStaticMarkup(
    <MemoryRouter><AppShell session={{ Issuer: 'https://idp.fixture', ID: 'user', admin }} /></MemoryRouter>,
  )
  expect(html).toContain('href="/app/workspaces"')
  expect(html).not.toContain('href="/app/jobs"')
})

it.each(['dev@example.org', undefined])('shows the login email instead of the subject (email=%s)', Email => {
  const session = { Issuer: 'https://idp.fixture', ID: 'opaque-subject', admin: false, Email }
  const html = renderToStaticMarkup(<MemoryRouter><AppShell session={session} /></MemoryRouter>)
  expect(html).not.toContain(session.ID)
  expect(html).toContain('Log out')
  expect(html).toContain('href="/app/profile"')
  expect(html).toContain(`>${Email || 'My profile'}</a>`)
})
