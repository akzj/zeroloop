import { SkillDetails } from './SkillDetails'
import { Fragment, useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react'
import { Link, useParams } from 'react-router-dom'
import { ArchiveButton } from './Archive'
import type { Agent } from '../api'
import { useHistoryWindow } from './HistoryTimeline'
import { MessageActions } from './MessageActions'
import { MessageMarkdown } from './MessageMarkdown'
import { Usage } from './Usage'
import { AgentJobs } from '../layout/JobControls'
import { stopAndCancel, agentControl, type AgentSnapshot, type ChatMessage, compactAgent, getImageKey, getImageViewer, postMessage, readViewerMessage, type MessageContent } from '../api'
import { prepareImages, type SealedImages } from '../imageBundle'
import type { AgentEvents } from '../layout/useAgentEvents'
import { useCatalog, isInactive } from '../layout/catalog'
import { CreateAgentDialog } from '../layout/CreateAgentDialog'
import { AgentExecutorDialog } from '../layout/AgentExecutorDialog'
import { AgentStateBadge } from '../layout/AgentStateBadge'
import { agentStateKey, hasLiveReply, type AgentState } from '../layout/useAgentStates'
import styles from './Chat.module.css'
import { checkViewerLogin } from '../viewerLogin'
import { replyRows } from './transcript'
import { subscribeReply } from './subscribeReply'
import { chatAction } from './chatAction'

export function Chat() {
  const { ws = '', agent = '' } = useParams<{ ws: string; agent: string }>()
  const { rows, agentStates, snapshots, events } = useCatalog()
  const selected = rows.find(row => row.workspace.id === ws)?.agents.find(item => item.agent_id === agent)
  const name = selected?.name ?? agent
  return <Conversation selected={selected} key={JSON.stringify([ws, agent, selected?.lifecycle])} workspace={ws} agent={agent} name={name} model={selected?.model} profile={selected?.llm_profile_id} snapshot={snapshots?.[agentStateKey(ws, agent)]} state={agentStates[agentStateKey(ws, agent)]} events={events} />
}

function Conversation({ selected, workspace, agent, name, model, profile, state, events, snapshot }: {
  selected?: Agent; workspace: string; agent: string; name: string; model?: string; profile?: string; state?: AgentState; snapshot?: AgentSnapshot; events: AgentEvents
}) {
  const { reload } = useCatalog()
  const [editing, setEditing] = useState<Agent>()
  const readOnly = isInactive(selected)
  const [showExecutorAccess, setShowExecutorAccess] = useState(false)
  const { transcript: { messages: liveMessages }, loading, error: loadError, addReceipt } = events
  const [text, setText] = useState('')
  const [sendError, setSendError] = useState<string | null>(null)
  const [compactNotice, setCompactNotice] = useState('')
  const compactResultSeen = useRef(false)
  useEffect(() => {
    function onResult(event: Event) {
      const { key, result } = (event as CustomEvent).detail
      if (key !== agentStateKey(workspace, agent)) return
      compactResultSeen.current = true
      setCompactNotice(result === 'compacted' ? 'Context compacted.' :
        result === 'empty' ? 'Nothing to compact yet.' : 'Context compaction failed. Try /compact again.')
    }
    window.addEventListener('agent-compact-result', onResult)
    return () => window.removeEventListener('agent-compact-result', onResult)
  }, [workspace, agent])
  useEffect(() => {
    if (!compactNotice) return
    const timeout = window.setTimeout(() => setCompactNotice(''), 6000)
    return () => window.clearTimeout(timeout)
  }, [compactNotice])
  const [jobNotice, setJobNotice] = useState('')
  const [busy, setBusy] = useState(false)
  const [files, setFiles] = useState<File[]>([])
  const [viewer, setViewer] = useState('')
  useEffect(() => {
    if (viewer) return
    const controller = new AbortController()
    void getImageViewer(workspace, agent, controller.signal).then(setViewer).catch(() => {
      if (!controller.signal.aborted) setSendError('Encrypted messaging unavailable. Retry when Viewer is available.')
    })
    return () => controller.abort()
  }, [workspace, agent, viewer])
  const composing = useRef(false)
  useLayoutEffect(() => {
    composing.current = !!text || files.length > 0 || busy
  }, [text, files, busy])
  useEffect(() => {
    if (!viewer) return
    const controller = new AbortController()
    void checkViewerLogin(viewer, controller.signal, () => !composing.current)
    return () => controller.abort()
  }, [viewer])
  const picker = useRef<HTMLInputElement>(null)
  const sending = useRef<{ text: string; id: string; files: File[]; images?: SealedImages } | null>(null)
  const sendRequest = useRef<AbortController | null>(null)
  const { messages, navigation, top, below, at, transcript, onScroll } = useHistoryWindow(workspace, agent, state, events.first, liveMessages)

  useEffect(() => () => sendRequest.current?.abort(), [])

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

  const [details, setDetails] = useState(false)
  const [clock, setClock] = useState(Date.now)
  useEffect(() => {
    if (!snapshot?.retry_at) return
    const timer = window.setInterval(() => setClock(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [snapshot?.retry_at])
  async function control(action: 'status' | 'stop' | 'resume' | 'compact', signal: AbortSignal) {
    let confirmed: AgentSnapshot | undefined
    if (action === 'status') setDetails(true)
    try {
      if (action === 'compact') {
        compactResultSeen.current = false
        setCompactNotice('')
        const { status } = await compactAgent(workspace, agent, signal)
        if (!compactResultSeen.current) setCompactNotice(status === 'empty' ? 'Nothing to compact yet.' : 'Context compaction requested.')
      } else {
        const result = await agentControl(workspace, agent, action, signal)
        confirmed = result
        if (result.state === 'offline' || result.state === 'unknown') throw new Error('Agent status unavailable.')
      }
    } finally {
      if (!signal.aborted) window.dispatchEvent(new CustomEvent('agent-refresh', { detail: confirmed }))
    }
  }

  async function button(action: 'stop-and-cancel' | 'status' | 'stop' | 'resume' | 'compact') {
    if (sendRequest.current) return
    if (action === 'status' && details) { setDetails(false); return }
    const controller = new AbortController()
    sendRequest.current = controller
    setBusy(true)
    setSendError(null)
    try {
      setJobNotice('')
      if (action === 'stop-and-cancel') {
        setDetails(true)
        try {
          const { stopped, confirmed, jobs } = await stopAndCancel(workspace, agent, controller.signal)
          setJobNotice([stopped ? 'Agent stopped.' : 'Agent stop unconfirmed. New jobs may still start.',
            confirmed ? `Queued jobs cancelled: ${jobs.cancelled} · Cancelling: ${jobs.cancelling} · Unknown: ${jobs.unknown}` :
              'Job cancellation unconfirmed. Check active jobs.'].join(' '))
        } finally {
          window.dispatchEvent(new Event('agent-refresh'))
          window.dispatchEvent(new Event('jobs-refresh'))
        }
      } else {
        await control(action, controller.signal)
      }
    }
    catch (err) {
      if (!controller.signal.aborted) setSendError(err instanceof Error ? err.message : 'Could not confirm Agent state.')
    } finally {
      sendRequest.current = null
      setBusy(false)
    }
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
      const action = chatAction(body, files.length)
      if (action !== 'message') {
        if (action === 'invalid') {
          setSendError('Use a control command without arguments or attachments.')
          return
        }
        await control(action, controller.signal)
        if (controller.signal.aborted) return
        setText('')
        sending.current = null
        return
      }
      if (sending.current?.text !== body || sending.current.files !== files) {
        sending.current = { text: body, id: crypto.randomUUID(), files }
      }
      const draft = sending.current
      if (!draft.images) {
        const origin = viewer || await getImageViewer(workspace, agent, controller.signal)
        setViewer(origin)
        draft.images = await prepareImages(
          () => getImageKey(origin, workspace, agent, draft.id, files.length, controller.signal),
          workspace, agent, draft.id, body, files,
        )
      }
      const next = await postMessage(workspace, agent, draft.id, draft.images, controller.signal)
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
        {model && <small title={`LLM profile · ${profile}`}>{model}</small>}
        {selected && <ArchiveButton agent={selected} state={state} />}
        {readOnly ? <div className={styles.runControls}>
          <Link to="/app/workspaces/archive">Archived agents</Link>
          <span>Read-only · Dispatched commands may still be running.</span>
          {navigation}
          <button aria-expanded={details} onClick={() => setDetails(!details)}>Details</button>
          {details && selected && <SkillDetails agent={selected} snapshot={snapshot} />}
          {details && <Usage workspace={workspace} agent={agent} readOnly />}
          {details && <AgentJobs workspace={workspace} agent={agent} calls={events.calls} />}
        </div> : <>
        {state && <AgentStateBadge state={state} />}
        {selected && <button type="button" className={styles.executorAccessButton} aria-haspopup="dialog"
          onClick={() => setEditing(selected)}>Edit agent</button>}
        <button type="button" className={styles.executorAccessButton} aria-haspopup="dialog"
          onClick={() => setShowExecutorAccess(true)}>Executor access</button>
        <div className={styles.runControls}>
          <span>{snapshot?.total_tokens ? 'Context ' + snapshot.total_tokens.toLocaleString() +
            (snapshot.auto_compact_limit ? ' / ' + snapshot.auto_compact_limit.toLocaleString() : '') : ''}
            {snapshot?.pending ? ' · ' + snapshot.pending + ' pending' : ''}
          </span>
          {snapshot?.can_stop && <button disabled={busy} onClick={() => void button('stop')}>Stop</button>}
          <button disabled={busy} onClick={() => {
            if (window.confirm('Stop this Agent and cancel all its active jobs? If the Worker is offline, only known jobs can be cancelled.')) void button('stop-and-cancel')
          }}>Stop &amp; cancel all jobs</button>
          {snapshot?.can_resume && <button disabled={busy} onClick={() => void button('resume')}>{state === 'recovering' ? 'Retry now' : 'Resume'}</button>}
          {snapshot?.can_compact && <button disabled={busy} onClick={() => void button('compact')}>Compact</button>}
          {navigation}
          <button aria-expanded={details} disabled={busy} onClick={() => void button('status')}>Status</button>
          {state === 'stopped' && snapshot?.stop_reason && <aside>Paused · {snapshot.stop_reason.replaceAll('_', ' ')}. {snapshot.retry_at ? 'Next check ' + new Date(snapshot.retry_at).toLocaleString() : 'Resume to start a new run allowance.'} Dispatched commands may still be running.</aside>}
          {state === 'stopped' && !snapshot?.stop_reason && <aside>Stopped. Dispatched commands may still be running. New messages queue until Resume.</aside>}
          {state === 'recovering' && snapshot?.retry_at && <aside>{snapshot.failure_code === 'compact_failed' ? 'Context compaction failed' : 'Model temporarily unavailable'} · Next retry in {Math.max(0, Math.ceil((Date.parse(snapshot.retry_at) - clock) / 1000))}s</aside>}
          {state === 'failed' && <aside>{snapshot?.failure_code === 'model_network_denied'
            ? 'Worker network policy blocked the model endpoint. Check the Base URL or contact your administrator.'
            : `Run failed · ${snapshot?.failure_code}. Check the cause before resuming.`}</aside>}
          {jobNotice && <aside role="status">{jobNotice}</aside>}
          {details && <aside role="status">{state ?? 'unknown'} · Revision {snapshot?.revision ?? '—'} · {snapshot?.pending ?? '—'} pending events · {snapshot?.deliveries ?? '—'} unconfirmed deliveries
            {snapshot?.failure_code && ' · ' + snapshot.failure_code}
            {snapshot?.recovery_attempts ? ' · Recovery ' + snapshot.recovery_attempts : ''}
          </aside>}
          {details && <Usage workspace={workspace} agent={agent} />}
          {details && <AgentJobs workspace={workspace} agent={agent} calls={events.calls} />}
        </div></>}
      </header>
      {!readOnly && editing && <CreateAgentDialog workspace={workspace} agent={editing}
        onDismiss={() => setEditing(undefined)} onCreated={() => { setEditing(undefined); void reload() }} />}
      {!readOnly && showExecutorAccess && <AgentExecutorDialog workspace={workspace} agent={agent} name={name}
        onDismiss={() => setShowExecutorAccess(false)} />}

      <div
        ref={transcript}
        className={styles.transcript}
        onScroll={e => onScroll(e.currentTarget)}
      >
        {loadError && <p className={styles.chatError} role="alert">{loadError}</p>}
        {loading && <p className={styles.placeholder}>Loading conversation…</p>}
        {!loading && !loadError && messages.length === 0 && (
          <div className={styles.welcome}>
            <span aria-hidden="true" className={styles.welcomeIcon} />
            <p>{readOnly ? 'No messages' : 'Message ' + name}</p>
          </div>
        )}
        <div className={styles.messages} role="log" aria-label="Messages">
          {top}
          {replyRows(messages, !readOnly && !loading && !!viewer).map(({ message, key }, index) => (
            <Fragment key={key}>
              <MessageRow highlighted={!!message && at === message.id} message={message} eager={index >= messages.length - 4}
                viewer={viewer} workspace={workspace} agent={agent} name={name}
                state={message ? undefined : state} unavailable={!!sendError} />
              {message && below(message, index)}
            </Fragment>
          ))}
        </div>
      </div>

      {!readOnly && <div className={styles.composerArea}>
        {state === 'compacting' && (
          <div className={styles.compacting} role="status">
            <svg viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor"
              strokeWidth="1.5" strokeLinecap="round" aria-hidden="true">
              <path d="M2.5 3v11.5a3 3 0 0 0 3 3H9M11 2.5h3.5a3 3 0 0 1 3 3V17M7 8h6M7 12h4" />
              <circle cx="2.5" cy="3" r="1.1" fill="currentColor" />
              <circle cx="17.5" cy="17" r="1.1" fill="currentColor" />
            </svg>
            <span>Compacting context · This can take a few minutes</span>
          </div>
        )}
        {state !== 'compacting' && compactNotice && <div className={styles.compacting} role="status">{compactNotice}</div>}
        {sendError && <p className={styles.chatError} role="alert">{sendError}</p>}
        <div className={styles.attachments}>
          {files.map((file, index) => <LocalImage key={index} file={file} disabled={busy}
            remove={() => setFiles(files.filter((_, i) => i !== index))} />)}
          <small>🔒 Encrypted chat · Your Worker and model can read messages.{' '}
            {selected?.parent_agent_id && 'Direct replies stay here. This agent may send necessary updates to its parent in plaintext. '}
            {viewer && <a href={`${viewer}/auth/login`} target="_blank" rel="noopener noreferrer">Sign in to Viewer</a>}
          </small>
        </div>
        <form className={styles.compose} onSubmit={e => void onSend(e)}
          onDragOver={e => e.preventDefault()} onDrop={e => { e.preventDefault(); attach(e.dataTransfer.files) }}>
          <input hidden ref={picker} type="file" accept="image/png,image/jpeg,image/webp" multiple disabled={busy}
            onChange={e => { if (e.target.files) attach(e.target.files); e.target.value = '' }} />
          <textarea
            className={styles.editor}
            aria-label="Message"
            placeholder={`Message ${name}… or /compact`}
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
            <button type="submit" disabled={busy || (!text.trim() && !files.length)}>{busy ? 'Sending…' : text.trim() === '/compact' ? 'Compact ↑' : 'Send encrypted ↑'}</button>
          </div>
        </form>
      </div>}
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

function PrivateMessage({ url, user, eager, draft, message }: {
  message?: ChatMessage
  url: string; user: boolean; eager: boolean; draft: string
}) {
  const immediate = useRef(eager)
  const container = useRef<HTMLDivElement>(null)
  const [content, setContent] = useState<MessageContent | 'login' | 'failed' | null>(null)
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    if (!url) return
    const controller = new AbortController()
    function load() {
      void readViewerMessage(url, controller.signal).then(data => {
        if (!controller.signal.aborted) setContent(data ?? 'login')
      }).catch(() => {
        if (!controller.signal.aborted) setContent('failed')
      })
    }
    if (immediate.current || attempt > 0) {
      load()
      return () => controller.abort()
    }
    const observer = new IntersectionObserver(entries => {
      if (!entries.some(entry => entry.isIntersecting)) return
      observer.disconnect()
      load()
    }, { rootMargin: '400px' })
    observer.observe(container.current!)
    return () => { observer.disconnect(); controller.abort() }
  }, [url, attempt])

  function retry() {
    setContent(null)
    setAttempt(n => n + 1)
  }
  useEffect(() => {
    if (content !== 'login') return
    window.addEventListener('focus', retry)
    return () => window.removeEventListener('focus', retry)
  }, [content])

  // Keep the same Markdown subtree while the Viewer fetch is pending.
  const body = content ?? (draft && attempt === 0 ? { text: draft, images: [] } : null)
  return <div ref={container} className={styles.messageBody}>
    {!body ? <span className={styles.messageStatus} role="status">Loading message…</span>
      : typeof body === 'string' ? (
        <div className={styles.messageStatus}>
          {body === 'login' ? 'Sign in to read this message.' : 'Could not load this message.'}
          <a href={url} target="_blank" rel="noopener noreferrer">Open in Viewer</a>
          <button type="button" onClick={retry}>Retry</button>
        </div>
      ) : <>
        {body.text && <MessageMarkdown preserveLineBreaks={user}>{body.text}</MessageMarkdown>}
        {body.images.length > 0 && (
          <div className={styles.gallery}>
            {body.images.map((src, index) => (
              <a key={index} href={url} target="_blank" rel="noopener noreferrer" title="Open in Viewer">
                <img src={src} alt={`Attachment ${index + 1}`} loading="lazy" />
              </a>
            ))}
          </div>
        )}
        {message && content && body.text && <MessageActions message={message} text={body.text} />}
      </>}
  </div>
}

function MessageRow({ message, highlighted, eager, viewer, workspace, agent, name, state, unavailable }: {
  message?: ChatMessage; highlighted?: boolean; eager: boolean; viewer: string; workspace: string; agent: string
  name: string; state?: AgentState; unavailable: boolean
}) {
  const [draft, setDraft] = useState('')
  const [complete, setComplete] = useState(false)
  const live = !message && hasLiveReply(state)
  useEffect(() => {
    if (!live) return
    return subscribeReply(viewer, workspace, agent, text => {
      setComplete(false)
      setDraft(text)
    }, () => setComplete(true))
  }, [live, viewer, workspace, agent])

  // Clear and the transcript travel over independent streams. Bound the
  // handoff in case a generation ends without producing a durable message.
  const finishing = !!draft && (complete || !live)
  useEffect(() => {
    if (!finishing) return
    const timer = window.setTimeout(() => setDraft(''), 3000)
    return () => window.clearTimeout(timer)
  }, [finishing])
  if (!message && (!draft || (!live && state !== 'idle'))) return null
  const kind = message?.kind ?? 'assistant'
  const [sender, avatar] = {
    user: [message?.from_agent ?? 'You', message?.from_agent ? '↳' : 'Y'],
    assistant: [name, '✦'],
    system: ['System', '!'],
  }[kind]
  return (
    <article id={message && `message-${message.id}`} tabIndex={-1} data-highlight={highlighted || undefined} className={styles[kind]} aria-busy={message ? undefined : true}>
      <header className={styles.kind}>
        <span className={styles.avatar} aria-hidden="true">{avatar}</span>
        <strong>{sender}</strong>
        {message?.from_agent && message.id.startsWith('update:') && <span>Update</span>}
        {message?.from_agent && message.id.startsWith('report:') && <span>Report</span>}
        {message?.delivery === 'pending' && <span className={styles.queued}>Queued</span>}
        {message ? <time dateTime={message.at} title={new Date(message.at).toLocaleString()}>
          {new Date(message.at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })}
        </time> : <span className={styles.queued}>{finishing ? 'Finishing…' : 'Writing…'}</span>}
      </header>
      {message && (kind === 'system' || message.from_agent) ? (
        <>
          <MessageMarkdown preserveLineBreaks={kind === 'user'}>{message.text}</MessageMarkdown>
          {message.text && <MessageActions message={message} text={message.text} />}
        </>
      ) : (!message || message.images?.format === 4) && viewer ? (
        <PrivateMessage message={message} eager={eager} user={kind === 'user'} draft={draft}
          url={message ? `${viewer}/images/${[workspace, message.agent_id, message.id].map(encodeURIComponent).join('/')}` : ''} />
      ) : <span className={styles.messageStatus}>{unavailable ? 'Message unavailable' : 'Loading message…'}</span>}
    </article>
  )
}
