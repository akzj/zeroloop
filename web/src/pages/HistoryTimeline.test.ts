import { expect, it } from 'vitest'
import { historySlice } from './HistoryTimeline'
import type { ChatPage } from '../api'

function page(start: number): ChatPage {
  return { next: start + 100, received_through: 0, messages: Array.from({ length: 100 }, (_, i) => ({
    id: String(start + i), workspace_id: 'ws', agent_id: 'a', at: '', kind: 'assistant', text: '',
  })) }
}

it('keeps absolute positions across a distant context jump and a live overlap', () => {
  const far = historySlice(page(280), 4000)
  expect([far.start, far.end, far.messages[50].id]).toEqual([280, 380, '330'])
  const adjacent = historySlice(page(3950), 4000)
  expect(adjacent.messages).toHaveLength(50)
  expect(adjacent.messages.at(-1)?.id).toBe('3999')
  expect(() => historySlice(page(4000), 4000)).toThrow()
})
