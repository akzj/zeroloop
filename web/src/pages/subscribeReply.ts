// The server counts UTF-8 bytes, while JavaScript string lengths count UTF-16 units.
export function subscribeReply(url: string, update: (text: string) => void) {
  const encoder = new TextEncoder()
  let active: EventSource | undefined
  let retry: number | undefined
  let attempt = ''
  let offset = 0
  let text = ''
  function reset() {
    attempt = ''
    offset = 0
    text = ''
  }
  function connect() {
    const query = attempt ? '?' + new URLSearchParams({ attempt, offset: String(offset) }) : ''
    const stream = new EventSource(url + query, { withCredentials: true })
    active = stream
    function reconnect() {
      if (active !== stream) return
      stream.close()
      active = undefined
      update('')
      retry = window.setTimeout(connect, 2000)
    }
    stream.onmessage = event => {
      if (active !== stream) return
      try {
        const frame = JSON.parse(event.data)
        if (frame.clear === true) {
          reset()
        } else {
          const delta = frame.delta ?? ''
          if (typeof frame.attempt !== 'string' || !frame.attempt || typeof delta !== 'string'
            || !Number.isSafeInteger(frame.offset) || frame.offset < 0) throw new Error('Invalid preview')
          if (frame.offset === 0) {
            reset()
            attempt = frame.attempt
          }
          if (frame.attempt !== attempt || frame.offset !== offset) {
            reconnect()
            return
          }
          text += delta
          offset += encoder.encode(delta).length
        }
        update(text)
      } catch {
        reset()
        reconnect()
      }
    }
    stream.onerror = reconnect
  }
  connect()
  return () => {
    window.clearTimeout(retry)
    active?.close()
    active = undefined
  }
}
