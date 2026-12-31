import { useEffect, useState } from 'react'
import { fetchSession, type ChatMessage, type ChatPage, type ToolCall } from '../api'
import { mergePage, unseenPage, type Transcript } from '../pages/transcript'

type Conversation = {
  key: string
  first?: number
  transcript: Transcript
  calls: ToolCall[]
  loading: boolean
  error: string | null
}

const empty = { first: undefined, transcript: { messages: [], confirmed: 0 }, calls: [], loading: true, error: null }

export function useAgentEvents(workspace?: string, agent?: string) {
  const key = JSON.stringify([workspace, agent])
  const [data, setData] = useState<Conversation>({ key, ...empty })
  if (data.key !== key) setData({ key, ...empty })

  useEffect(() => {
    if (!workspace || !agent) return
    const endpoint = `/v1/workspaces/${encodeURIComponent(workspace)}/agents/${encodeURIComponent(agent)}/events`
    const controller = new AbortController()
    let stream: EventSource | undefined
    let reconnect: number | undefined
    let next: number | undefined
    let received = 0
    let checkedSession = false
    function update(change: (current: Conversation) => Conversation) {
      setData(current => !controller.signal.aborted && current.key === key ? change(current) : current)
    }

    function connect() {
      const source = new EventSource(next === undefined ? endpoint : `${endpoint}?after=${next}:${received}`)
      stream = source
      const current = () => !controller.signal.aborted && stream === source
      source.onopen = () => {
        if (!current()) return
        checkedSession = false
        update(previous => ({ ...previous, error: null }))
      }
      function reconnectStream() {
        if (!current()) return
        source.close()
        stream = undefined
        update(previous => ({ ...previous, error: 'Live updates disconnected. Reconnecting…' }))
        if (!checkedSession) {
          checkedSession = true
          void fetchSession(controller.signal).catch(() => {})
        }
        reconnect = window.setTimeout(connect, 2000)
      }
      source.onerror = reconnectStream
      source.addEventListener('chat-page', (event: MessageEvent<string>) => {
        if (!current()) return
        let page: ChatPage
        try {
          page = JSON.parse(event.data)
          if (!Array.isArray(page.messages) || !Number.isSafeInteger(page.next) ||
              page.next < page.messages.length || !Number.isSafeInteger(page.received_through) ||
              page.received_through < 0) return
        } catch {
          return
        }
        const unseen = unseenPage(next, page)
        if (!unseen) {
          reconnectStream()
          return
        }
        next = Math.max(next ?? 0, page.next)
        received = Math.max(received, page.received_through)
        update(previous => ({ ...previous, first: previous.first ?? page.next - page.messages.length, transcript: mergePage(previous.transcript, unseen), loading: false }))
      })
      source.addEventListener('tool-calls', (event: MessageEvent<string>) => {
        if (!current()) return
        try {
          const calls: ToolCall[] = JSON.parse(event.data)
          if (Array.isArray(calls)) update(previous => ({ ...previous, calls }))
        } catch {
          // A subsequent snapshot can still update the sidebar.
        }
      })
      source.addEventListener('reset', () => {
        if (!current()) return
        source.close()
        stream = undefined
        next = undefined
        received = 0
        setData({ key, ...empty })
        connect()
      })
      source.addEventListener('session-ended', () => {
        if (!current()) return
        source.close()
        stream = undefined
        window.location.assign('/auth/login')
      })
    }

    connect()
    return () => {
      controller.abort()
      stream?.close()
      window.clearTimeout(reconnect)
    }
  }, [key, workspace, agent])

  function addReceipt(message: ChatMessage) {
    setData(current => {
      if (current.key !== key || current.transcript.messages.some(item => item.id === message.id)) return current
      return { ...current, transcript: { ...current.transcript, messages: [...current.transcript.messages, message] } }
    })
  }

  return { ...(data.key === key ? data : empty), addReceipt }
}

export type AgentEvents = ReturnType<typeof useAgentEvents>
