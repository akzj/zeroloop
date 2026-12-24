import { useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { Link, useParams } from 'react-router-dom'
import { MessageMarkdown } from './MessageMarkdown'
import { listMessages, postMessage } from '../api'
import { mergePage, type Transcript } from './transcript'
import { useCatalog } from '../layout/catalog'
import { AgentExecutorDialog } from '../layout/AgentExecutorDialog'
import { AgentStateBadge } from '../layout/AgentStateBadge'
import { agentStateKey, type AgentState } from '../layout/useAgentStates'
import styles from './Chat.module.css'

export function Chat() {
  const { ws = '', agent = '' } = useParams<{ ws: string; agent: string }>()
  const { rows, agentStates } = useCatalog()
  const name = rows.find(row => row.workspace.id === ws)?.agents.find(item => item.agent_id === agent)?.name ?? agent
  return <Conversation key={JSON.stringify([ws, agent])} workspace={ws} agent={agent} name={name} state={agentStates[agentStateKey(ws, agent)]} />
}

function Conversation({ workspace, agent, name, state }: { workspace: string; agent: string; name: string; state?: AgentState }) {
  const [showExecutorAccess, setShowExecutorAccess] = useState(false)
  const [{ messages }, setTranscript] = useState<Transcript>({ messages: [], confirmed: 0 })
  const [text, setText] = useState('')
  const [loadError, setLoadError] = useState<string | null>(null)
  const [sendError, setSendError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const sending = useRef<{ text: string; id: string } | null>(null)
  const sendRequest = useRef<AbortController | null>(null)
  const transcript = useRef<HTMLDivElement>(null)
  const keepBottom = useRef(true)

  useEffect(() => {
    const controller = new AbortController()
    let pending = false
    let after: number | 'latest' = 'latest'
    async function refresh() {
      if (pending) return
      pending = true
      try {
        const page = await listMessages(workspace, agent, after, controller.signal)
        if (!controller.signal.aborted) {
          after = page.next
          setTranscript(current => mergePage(current, page))
          setLoadError(null)
        }
      } catch (err: unknown) {
        if (!controller.signal.aborted) setLoadError(err instanceof Error ? err.message : 'Could not load chat.')
      } finally {
        if (!controller.signal.aborted) setLoading(false)
        pending = false
      }
    }
    void refresh()
    const timer = window.setInterval(() => void refresh(), 2000)
    return () => {
      controller.abort()
      sendRequest.current?.abort()
      window.clearInterval(timer)
    }
  }, [workspace, agent])

  useLayoutEffect(() => {
    const area = transcript.current
    if (area && keepBottom.current) area.scrollTop = area.scrollHeight
  }, [messages.length])

  async function onSend(e: FormEvent) {
    e.preventDefault()
    const body = text.trim()
    if (!body || sendRequest.current) return
    const controller = new AbortController()
    sendRequest.current = controller
    setBusy(true)
    setSendError(null)
    try {
      if (sending.current?.text !== body) {
        sending.current = { text: body, id: crypto.randomUUID() }
      }
      const next = await postMessage(workspace, agent, sending.current.id, body, controller.signal)
      if (controller.signal.aborted) return
      sending.current = null
      setTranscript(current => current.messages.some(msg => msg.id === next.id)
        ? current : { ...current, messages: [...current.messages, next] })
      setText('')
    } catch (err: unknown) {
      if (!controller.signal.aborted) setSendError(err instanceof Error ? err.message : 'Could not send message.')
    } finally {
      sendRequest.current = null
      if (!controller.signal.aborted) setBusy(false)
    }
  }

  return (
    <section className={styles.conversation} aria-label={`Chat with ${name}`}>
      <header className={styles.chatHeader}>
        <Link to="/app/workspaces" title="Manage workspaces">{workspace}</Link>
        <span className={styles.separator} aria-hidden="true">/</span>
        <h1 title={agent}>{name}</h1>
        {state && <AgentStateBadge state={state} />}
        <button type="button" className={styles.executorAccessButton} aria-haspopup="dialog"
          onClick={() => setShowExecutorAccess(true)}>Executor access</button>
      </header>
      {showExecutorAccess && <AgentExecutorDialog workspace={workspace} agent={agent} name={name}
        onDismiss={() => setShowExecutorAccess(false)} />}

      <div
        ref={transcript}
        className={styles.transcript}
        onScroll={e => {
          const el = e.currentTarget
          keepBottom.current = el.scrollHeight - el.clientHeight - el.scrollTop <= 2
        }}
      >
        {loadError && <p className={styles.chatError} role="alert">{loadError}</p>}
        {loading && <p className={styles.placeholder}>Loading conversation…</p>}
        {!loading && !loadError && messages.length === 0 && (
          <div className={styles.welcome}>
            <span aria-hidden="true" className={styles.welcomeIcon} />
            <p>Message {name}</p>
          </div>
        )}
        <div className={styles.messages} role="log" aria-label="Messages">
          {messages.map(message => (
            <article key={message.id} className={styles[message.kind]}>
              <header className={styles.kind}>
                <span className={styles.avatar} aria-hidden="true">{message.kind === 'assistant' ? '✦' : message.from_agent ? '↳' : 'Y'}</span>
                <strong>{message.from_agent ?? (message.kind === 'assistant' ? name : 'You')}</strong>
                {message.delivery === 'pending' && <span className={styles.queued}>Queued</span>}
                <time dateTime={message.at} title={new Date(message.at).toLocaleString()}>
                  {new Date(message.at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })}
                </time>
              </header>
              <MessageMarkdown preserveLineBreaks={message.kind === 'user'}>{message.text}</MessageMarkdown>
            </article>
          ))}
        </div>
      </div>

      <div className={styles.composerArea}>
        {sendError && <p className={styles.chatError} role="alert">{sendError}</p>}
        <form className={styles.compose} onSubmit={e => void onSend(e)}>
          <textarea
            className={styles.editor}
            aria-label="Message"
            placeholder={`Message ${name}…`}
            value={text}
            onChange={e => setText(e.target.value)}
            onKeyDown={e => {
              if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault()
                e.currentTarget.form?.requestSubmit()
              }
            }}
            rows={2}
            disabled={busy}
            required
          />
          <div className={styles.composeActions}>
            <span>Shift + Enter for a new line</span>
            <button type="submit" disabled={busy || !text.trim()}>{busy ? 'Sending…' : 'Send ↑'}</button>
          </div>
        </form>
      </div>
    </section>
  )
}
