export function chatAction(text: string, attachmentCount: number) {
  const body = text.trim()
  if (!/^\/compact(?:\s|$)/.test(body)) return 'message'
  return body === '/compact' && !attachmentCount ? 'compact' : 'invalid'
}
