import { useEffect, useRef, useState } from 'react'
import { createAgent, type ChatMessage } from '../api'
import { useCatalog } from '../layout/catalog'
import styles from './Chat.module.css'

export function MessageActions({ message, text }: { message: ChatMessage; text: string }) {
  const { rows, agentCreated } = useCatalog()
  const [notice, setNotice] = useState('')
  const [creating, setCreating] = useState(false)
  const active = useRef(true)
  const timer = useRef<number | undefined>(undefined)
  useEffect(() => {
    active.current = true
    return () => { active.current = false; window.clearTimeout(timer.current) }
  }, [])

  async function copy() {
    try {
      await navigator.clipboard.writeText(text)
      if (!active.current) return
      window.clearTimeout(timer.current)
      setNotice('Copied')
      timer.current = window.setTimeout(() => setNotice(''), 1800)
    } catch { setNotice('Copy failed. Select the text to copy it.') }
  }

  const workspace = message.workspace_id
  const source = message.kind === 'assistant' && rows.find(row => row.workspace.id === workspace)
    ?.agents.find(agent => agent.agent_id === message.agent_id)
  async function branch() {
    if (!source || creating) return
    setCreating(true)
    window.clearTimeout(timer.current)
    setNotice('')
    try {
      const suffix = crypto.randomUUID().slice(0, 8)
      const name = `${source.name.slice(0, 47)}-branch-${suffix}`
      const created = await createAgent(workspace, `branch-${suffix}`, name, source.llm_profile_id, {
        agent_id: message.agent_id, message_id: message.id,
      })
      if (active.current) agentCreated(workspace, created)
    } catch {
      setNotice('Could not create the branch. Check the workspace and try again.')
      setCreating(false)
    }
  }

  return <div className={styles.messageActions}>
    <button type="button" title="Copy" aria-label="Copy" onClick={copy} disabled={creating}>
      <svg viewBox="0 0 24 24" aria-hidden="true">
        {notice === 'Copied' ? <path d="m4 12 5 5L20 6" /> : <>
          <rect x="3" y="7" width="14" height="14" rx="3.5" />
          <path d="M7.5 4.5A3.5 3.5 0 0 1 10.4 3h7.1A3.5 3.5 0 0 1 21 6.5v7.1a3.5 3.5 0 0 1-1.5 2.9" />
        </>}
      </svg>
    </button>
    {source && <button type="button" title="Branch in new chat" aria-label="Branch in new chat" onClick={branch} disabled={creating}>
      <svg viewBox="0 0 24 24" aria-hidden="true">
        <path d="M2 12h6c5 0 4-7 9-7M8 12c5 0 4 7 9 7" />
        <circle cx="19.5" cy="5" r="2.5" /><circle cx="19.5" cy="19" r="2.5" />
      </svg>
    </button>}
    <span role="status">{creating ? 'Creating branch…' : notice}</span>
  </div>
}
