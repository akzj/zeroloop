import { useEffect, useState } from 'react'
import { Navigate, Route, Routes } from 'react-router-dom'
import { fetchSession, type Login } from './api'
import { AppShell } from './layout/AppShell'
import { Workbench } from './layout/Workbench'
import { Enrollment } from './pages/Enrollment'
import { Admin } from './pages/Admin'
import { Alerts } from './pages/Alerts'
import { Archive } from './pages/Archive'
import { Chat } from './pages/Chat'
import { ProfilePage } from './pages/LLMProfiles'
import { Home } from './pages/Home'
import { Status } from './pages/Status'
import { Workspaces } from './pages/Workspaces'
import styles from './App.module.css'

export default function App() {
  const [session, setSession] = useState<Login | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    let cancelled = false
    void fetchSession()
      .then((s) => {
        if (!cancelled) setSession(s)
      })
      .catch((err: unknown) => {
        if (!cancelled) setError(err instanceof Error ? err.message : 'session failed')
      })
    return () => {
      cancelled = true
    }
  }, [])

  if (error && !session) {
    return (
      <div className={styles.boot}>
        <p>{error}</p>
      </div>
    )
  }

  if (!session) {
    return (
      <div className={styles.boot}>
        <p>Loading session…</p>
      </div>
    )
  }

  return (
    <Routes>
      <Route path="/" element={<Navigate to="/app" replace />} />
      <Route path="/app" element={<AppShell session={session} />}>
        <Route index element={<Home session={session} />} />
        <Route path="profile" element={<ProfilePage session={session} />} />
        <Route path="workspaces" element={<Workbench />}>
          <Route index element={<Workspaces />} />
          <Route path="archive" element={<Archive />} />
          <Route path=":ws/agents/:agent" element={<Chat />} />
        </Route>
        {session.admin && <>
          <Route path="alerts" element={<Alerts />} />
          <Route path="admin/enrollment" element={<Enrollment />} />
          <Route path="admin" element={<Admin session={session} />} />
          <Route path="status" element={<Status />} />
        </>}
      </Route>
      <Route path="*" element={<Navigate to="/app" replace />} />
    </Routes>
  )
}
