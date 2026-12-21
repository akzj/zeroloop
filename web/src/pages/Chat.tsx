import { useEffect, useRef, useState, type FormEvent } from 'react'
import { Link, useParams } from 'react-router-dom'
import { listMessages, postMessage, type ChatMessage } from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

export function Chat() {
  const { ws = '', agent = '' } = useParams<{ ws: string; agent: string }>()
  const [messages, setMessages] = useState<ChatMessage[]>([])
  const [text, setText] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const sending = useRef<{ target: string; text: string; id: string } | null>(null)

  useEffect(() => {
    let cancelled = false
    let pending = false
    async function refresh(initial: boolean) {
      if (pending) return
      pending = true
      try {
        const next = await listMessages(ws, agent)
        if (!cancelled) {
          setMessages(next)
          if (initial) setError(null)
        }
      } catch (err: unknown) {
        if (!cancelled && initial) setError(err instanceof Error ? err.message : 'load failed')
      } finally {
        pending = false
      }
    }
    void refresh(true)
    const interval = window.setInterval(() => void refresh(false), 2000)
    return () => {
      cancelled = true
      window.clearInterval(interval)
    }
  }, [ws, agent])

  async function onSend(e: FormEvent) {
    e.preventDefault()
    const body = text.trim()
    if (!body || busy) return
    setBusy(true)
    setError(null)
    try {
      const target = JSON.stringify([ws, agent])
      if (sending.current?.target !== target || sending.current.text !== body) {
        sending.current = { target, text: body, id: crypto.randomUUID() }
      }
      const next = await postMessage(ws, agent, sending.current.id, body)
      sending.current = null
      setMessages((current) => current.some((msg) => msg.id === next.id) ? current : [...current, next])
      setText('')
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : 'send failed')
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className={styles.page}>
      <p className={chatStyles.crumb}>
        <Link to="/app/workspaces">Workspaces</Link>
        <span> / {ws} / {agent}</span>
      </p>
      <h1 className={styles.title}>Chat</h1>
      <p className={styles.lead}>Messages are delivered to the Agent’s inbox. Replies appear as the Agent sends them.</p>
      {error ? <p className={chatStyles.error}>{error}</p> : null}

      <div className={chatStyles.transcript} aria-live="polite">
        {messages.length === 0 ? (
          <p className={styles.lead}>No messages yet.</p>
        ) : (
          messages.map((m) => (
            <article key={m.id} className={m.kind === 'user' ? chatStyles.user : chatStyles.assistant}>
              <header className={chatStyles.kind}>
                {m.from_agent ? `Agent ${m.from_agent}` : m.kind}
                {m.delivery === 'pending' ? ' · queued' : ''}
              </header>
              <p className={chatStyles.text}>{m.text}</p>
            </article>
          ))
        )}
      </div>

      <form className={chatStyles.compose} onSubmit={(e) => void onSend(e)}>
        <input
          className={chatStyles.input}
          value={text}
          onChange={(e) => setText(e.target.value)}
          placeholder="Message…"
          disabled={busy}
          required
        />
        <button className={chatStyles.button} type="submit" disabled={busy}>
          Send
        </button>
      </form>
    </section>
  )
}
