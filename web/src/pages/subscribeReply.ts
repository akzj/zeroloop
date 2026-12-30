const encoder = new TextEncoder()
const decoder = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true })

async function previewKey(url: string, signal: AbortSignal) {
  const response = await fetch(url, {
    credentials: 'include', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer', signal,
  })
  if (!response.ok) throw new Error('Preview access denied')
  const bytes = new Uint8Array(await response.arrayBuffer())
  try {
    if (bytes.length !== 32) throw new Error('Invalid preview key')
    return await crypto.subtle.importKey('raw', bytes, 'AES-GCM', false, ['decrypt'])
  } finally {
    bytes.fill(0)
  }
}

// A cursor advances only after successful authentication of a complete block.
// The Center carries ciphertext. Only the trusted Viewer can grant its draft key.
export function subscribeReply(viewer: string, workspace: string, agent: string, update: (text: string) => void,
  onComplete: () => void = () => update('')) {
  const ws = encodeURIComponent(workspace)
  const id = encodeURIComponent(agent)
  const url = `/v1/workspaces/${ws}/agents/${id}/reply-stream`
  let active: EventSource | undefined
  let retry: number | undefined
  let abort: AbortController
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
    const stream = new EventSource(url + query)
    active = stream
    abort = new AbortController()
    let key: CryptoKey | undefined
    let refresh = 0
    function reconnect() {
      if (active !== stream) return
      stream.close()
      abort.abort()
      active = undefined
      update('')
      retry = window.setTimeout(connect, 2000)
    }
    async function consume(data: string) {
      if (active !== stream) return
      const frame = JSON.parse(data)
      if (frame.clear === true) {
        const hadDraft = !!text
        reset()
        key = undefined
        if (hadDraft) onComplete()
        return
      }
      if (typeof frame.attempt !== 'string' || !/^[a-zA-Z0-9_-]{1,128}$/.test(frame.attempt)
        || !Number.isSafeInteger(frame.offset) || frame.offset < 0) throw new Error('Invalid preview')
      if (frame.offset === 0 && attempt !== frame.attempt) key = undefined
      if (frame.offset !== 0 && (frame.attempt !== attempt || frame.offset !== offset)) {
        reconnect()
        return
      }
      if (!key || Date.now() >= refresh) {
        key = await previewKey(`${viewer}/v1/replies/${ws}/${id}/keys/${frame.attempt}`,
          AbortSignal.any([abort.signal, AbortSignal.timeout(5000)]))
        if (active !== stream) return
        refresh = Date.now() + 30000
      }
      if (frame.sealed !== undefined) {
        const raw = Uint8Array.from(atob(frame.sealed), c => c.charCodeAt(0))
        if (raw.length <= 28 || frame.offset + raw.length - 28 > 128 * 1024) throw new Error('Invalid block length')
        const aad = encoder.encode(['zeroloop-preview', workspace, agent, frame.attempt, frame.offset].join('\n'))
        const plain = await crypto.subtle.decrypt({ name: 'AES-GCM', iv: raw.subarray(0, 12), additionalData: aad }, key, raw.subarray(12))
        if (active !== stream) return
        text = (frame.offset === 0 ? '' : text) + decoder.decode(plain)
        offset = frame.offset + plain.byteLength
        attempt = frame.attempt
      }
      update(text)
    }
    // Key fetch and WebCrypto are asynchronous. Apply frames in wire order.
    let queue = Promise.resolve()
    stream.onmessage = event => {
      queue = queue.then(() => consume(event.data)).catch(() => {
        if (active !== stream) return
        reset()
        reconnect()
      })
    }
    stream.onerror = reconnect
  }
  connect()
  return () => {
    window.clearTimeout(retry)
    abort.abort()
    active?.close()
    active = undefined
  }
}
