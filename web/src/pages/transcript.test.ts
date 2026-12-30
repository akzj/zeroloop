import { expect, it } from 'vitest'
import type { ChatMessage } from '../api'
import { mergePage, replyRows, unseenPage } from './transcript'

const receipt: ChatMessage = {
  workspace_id: 'ws', agent_id: 'a', id: 'sent', text: 'hello', at: '2026-01-01T00:00:00Z',
  kind: 'user', workspace_seq: 5, delivery: 'pending',
}

it('keeps an early POST receipt after earlier replies and confirms it only once', () => {
  const reply: ChatMessage = { ...receipt, id: 'reply', kind: 'assistant', delivery: undefined, workspace_seq: undefined }
  const first = mergePage({ messages: [receipt], confirmed: 0 }, { messages: [reply], next: 1, received_through: 4 })
  expect(first.messages).toEqual([reply, receipt])
  const second = mergePage(first, { messages: [receipt], next: 2, received_through: 4 })
  expect(second.messages).toEqual([reply, receipt])
  expect(second.confirmed).toBe(2)
})

it('keeps idle polls stable and applies delivery acknowledgments without new messages', () => {
  const current = { messages: [receipt], confirmed: 1 }
  expect(mergePage(current, { messages: [], next: 1, received_through: 4 })).toBe(current)
  const updated = mergePage(current, { messages: [], next: 1, received_through: 5 })
  expect(updated.messages[0].delivery).toBe('delivered')
})


it('trims replayed stream pages and detects a cursor gap', () => {
  const reply: ChatMessage = { ...receipt, id: 'reply', kind: 'assistant' }
  const page = { messages: [receipt, reply], next: 5, received_through: 6 }
  expect(unseenPage(2, page)).toBeNull()
  expect(unseenPage(3, page)).toEqual(page)
  expect(unseenPage(4, page)?.messages).toEqual([reply])
  expect(unseenPage(5, page)?.messages).toEqual([])
})

it('promotes the preview in place even when a user receipt moves past the reply', () => {
  const first: ChatMessage = { ...receipt, kind: 'assistant', id: 'first' }
  const answer: ChatMessage = { ...first, id: 'answer' }
  const before = replyRows([first, receipt], true)
  const after = replyRows([first, answer, receipt], true)
  expect(after[1].key).toBe(before[2].key)
  expect(after[2].key).toBe(before[1].key)
  expect(new Set(after.map(row => row.key)).size).toBe(4)
  expect(replyRows([first, answer, receipt], false)).toEqual(after.slice(0, -1))
})
