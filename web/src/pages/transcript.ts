import type { ChatMessage, ChatPage } from '../api'

// POST receipts can arrive before the stream page containing them and earlier replies.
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


// Return null when the stream skips part of the transcript. The caller can
// reconnect at its last applied cursor to fill in the gap.
export function unseenPage(next: number | undefined, page: ChatPage): ChatPage | null {
  if (next === undefined) return page
  const start = page.next - page.messages.length
  if (start > next) return null
  return start < next ? { ...page, messages: page.messages.slice(next - start) } : page
}
