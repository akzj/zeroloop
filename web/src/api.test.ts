import { describe, expect, it } from 'vitest'
import type { ChatMessage, Session } from './api'

describe('session shape', () => {
  it('matches Center GET /v1/session JSON fields', () => {
    const sample: Session = { Issuer: 'https://idp.example', ID: 'user-a' }
    expect(sample.Issuer).toContain('https://')
    expect(sample.ID).toBe('user-a')
  })
})

describe('chat message shape', () => {
  it('matches Center transcript JSON', () => {
    const sample: ChatMessage = {
      id: 'm1',
      workspace_id: 'ws',
      agent_id: 'agent',
      kind: 'assistant',
      text: 'echo: hi',
      at: '2026-01-01T00:00:00Z',
    }
    expect(sample.kind).toBe('assistant')
  })
})
