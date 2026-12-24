import type { ChatMessage, ChatPage } from '../api'

// POST receipts can arrive before the poll containing them and earlier replies.
export type Transcript = { messages: ChatMessage[]; confirmed: number }

export function mergePage(current: Transcript, page: ChatPage): Transcript {
  const { messages, confirmed } = current
  const delivered = (msg: ChatMessage) => msg.delivery === 'pending' &&
    msg.workspace_seq !== undefined && msg.workspace_seq <= page.received_through
  if (!page.messages.length && !messages.some(delivered)) return current

  const incoming = new Set(page.messages.map(msg => msg.id))
  const receipts = messages.slice(confirmed).filter(msg => !incoming.has(msg.id))
  const ordered = [...messages.slice(0, confirmed), ...page.messages, ...receipts]
  return {
    messages: ordered.map(msg => delivered(msg) ? { ...msg, delivery: 'delivered' } : msg),
    confirmed: confirmed + page.messages.length,
  }
}
