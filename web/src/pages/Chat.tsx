import { useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { Link, useParams } from 'react-router-dom'
import { MessageMarkdown } from './MessageMarkdown'
import { getImageKey, getImageViewer, postMessage } from '../api'
import { prepareImages, type SealedImages } from '../imageBundle'
import type { AgentEvents } from '../layout/useAgentEvents'
import { useCatalog } from '../layout/catalog'
import { AgentExecutorDialog } from '../layout/AgentExecutorDialog'
import { AgentStateBadge } from '../layout/AgentStateBadge'
import { agentStateKey, type AgentState } from '../layout/useAgentStates'
import styles from './Chat.module.css'

export function Chat() {
  const { ws = '', agent = '' } = useParams<{ ws: string; agent: string }>()
  const { rows, agentStates, events } = useCatalog()
  const name = rows.find(row => row.workspace.id === ws)?.agents.find(item => item.agent_id === agent)?.name ?? agent
  return <Conversation key={JSON.stringify([ws, agent])} workspace={ws} agent={agent} name={name} state={agentStates[agentStateKey(ws, agent)]} events={events} />
}

function Conversation({ workspace, agent, name, state, events }: {
  workspace: string; agent: string; name: string; state?: AgentState; events: AgentEvents
}) {
  const [showExecutorAccess, setShowExecutorAccess] = useState(false)
  const { transcript: { messages }, loading, error: loadError, addReceipt } = events
  const [text, setText] = useState('')
  const [sendError, setSendError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [files, setFiles] = useState<File[]>([])
  const [viewer, setViewer] = useState('')
  const [encryptText, setEncryptText] = useState(false)
  const encrypted = encryptText || files.length > 0
  const needsViewer = encrypted || messages.some(message => message.images)
  useEffect(() => {
    if (!needsViewer || viewer) return
    const controller = new AbortController()
    void getImageViewer(workspace, agent, controller.signal).then(setViewer).catch(() => {
      // Text chat remains usable when image viewing is disabled.
    })
    return () => controller.abort()
  }, [workspace, agent, needsViewer, viewer])
  const picker = useRef<HTMLInputElement>(null)
  const sending = useRef<{ text: string; id: string; files: File[]; encrypted: boolean; images?: SealedImages } | null>(null)
  const sendRequest = useRef<AbortController | null>(null)
  const transcript = useRef<HTMLDivElement>(null)
  const keepBottom = useRef(true)

  useEffect(() => () => sendRequest.current?.abort(), [])

  useLayoutEffect(() => {
    const area = transcript.current
    if (area && keepBottom.current) area.scrollTop = area.scrollHeight
  }, [messages.length])

  function attach(list: FileList) {
    if (busy || !list.length) return
    const next = [...files, ...Array.from(list)]
    if (next.length > 4 || next.some(file => !['image/png', 'image/jpeg', 'image/webp'].includes(file.type) || file.size > 10 * 1024 * 1024)) {
      setSendError('Choose up to four PNG, JPEG or WebP images, at most 10 MiB each.')
      return
    }
    setSendError(null)
    setFiles(next)
  }

  async function onSend(e: FormEvent) {
    e.preventDefault()
    const body = text.trim()
    if ((!body && !files.length) || sendRequest.current) return
    const controller = new AbortController()
    sendRequest.current = controller
    setBusy(true)
    setSendError(null)
    try {
      if (sending.current?.text !== body || sending.current.files !== files || sending.current.encrypted !== encrypted) {
        sending.current = { text: body, id: crypto.randomUUID(), files, encrypted }
      }
      const draft = sending.current
      if (encrypted && !draft.images) {
        const origin = viewer || await getImageViewer(workspace, agent, controller.signal)
        setViewer(origin)
        draft.images = await prepareImages(
          () => getImageKey(origin, workspace, agent, draft.id, files.length, controller.signal),
          workspace, agent, draft.id, body, files,
        )
      }
      const next = await postMessage(workspace, agent, draft.id, encrypted ? '' : body, controller.signal, draft.images)
      if (controller.signal.aborted) return
      sending.current = null
      addReceipt(next)
      setFiles([])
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
          {messages.map(message => {
            const [sender, avatar] = {
              user: [message.from_agent ?? 'You', message.from_agent ? '↳' : 'Y'],
              assistant: [name, '✦'],
              system: ['System', '!'],
            }[message.kind]
            return (
              <article key={message.id} className={styles[message.kind]}>
                <header className={styles.kind}>
                  <span className={styles.avatar} aria-hidden="true">{avatar}</span>
                  <strong>{sender}</strong>
                  {message.delivery === 'pending' && <span className={styles.queued}>Queued</span>}
                  <time dateTime={message.at} title={new Date(message.at).toLocaleString()}>
                    {new Date(message.at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })}
                  </time>
                </header>
                {message.images && <p>🔒 {message.images.count ? `Encrypted message · ${message.images.count} image(s)` : 'Encrypted text'} · {viewer ? (
                  <a target="_blank" rel="noopener noreferrer" href={`${viewer}/images/${[workspace, agent, message.id].map(encodeURIComponent).join('/')}`}>View in Viewer</a>
                ) : 'Viewer unavailable'}</p>}
                <MessageMarkdown preserveLineBreaks={message.kind === 'user'}>{message.text}</MessageMarkdown>
              </article>
            )
          })}
        </div>
      </div>

      <div className={styles.composerArea}>
        {sendError && <p className={styles.chatError} role="alert">{sendError}</p>}
        {encrypted && <div className={styles.attachments}>
          {files.map((file, index) => <LocalImage key={index} file={file} disabled={busy}
            remove={() => setFiles(files.filter((_, i) => i !== index))} />)}
          <small>The Worker decrypts your message for the AI model. The Agent’s replies are not encrypted by this option.{' '}
            {viewer && <a href={`${viewer}/auth/login`} target="_blank" rel="noopener noreferrer">Sign in to Viewer</a>}
          </small>
        </div>}
        <form className={styles.compose} onSubmit={e => void onSend(e)}
          onDragOver={e => e.preventDefault()} onDrop={e => { e.preventDefault(); attach(e.dataTransfer.files) }}>
          <input hidden ref={picker} type="file" accept="image/png,image/jpeg,image/webp" multiple disabled={busy}
            onChange={e => { if (e.target.files) attach(e.target.files); e.target.value = '' }} />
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
            required={!files.length}
            onPaste={e => { if (e.clipboardData.files.length) { e.preventDefault(); attach(e.clipboardData.files) } }}
          />
          <div className={styles.composeActions}>
            <button type="button" disabled={busy || files.length >= 4} onClick={() => picker.current?.click()}>+ Image</button>
            <label><input type="checkbox" checked={encrypted} disabled={busy || files.length > 0}
              onChange={e => setEncryptText(e.target.checked)} /> Encrypt message</label>
            <button type="submit" disabled={busy || (!text.trim() && !files.length)}>{busy ? 'Sending…' : encrypted ? 'Send encrypted ↑' : 'Send ↑'}</button>
          </div>
        </form>
      </div>
    </section>
  )
}

function LocalImage({ file, disabled, remove }: { file: File; disabled: boolean; remove: () => void }) {
  const ref = useRef<HTMLImageElement>(null)
  useEffect(() => {
    const url = URL.createObjectURL(file)
    if (ref.current) ref.current.src = url
    return () => URL.revokeObjectURL(url)
  }, [file])
  return <button type="button" disabled={disabled} onClick={remove} aria-label="Remove image">
    <img ref={ref} width={72} height={60} alt="Attachment preview" /> ×
  </button>
}
