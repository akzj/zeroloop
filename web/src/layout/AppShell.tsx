import { NavLink, Outlet, useMatch } from 'react-router-dom'
import type { Login } from '../api'
import { logout } from '../api'
import styles from './AppShell.module.css'

type Props = {
  session: Login
}

export function AppShell({ session }: Props) {
  const workbench = useMatch('/app/workspaces/*')
  return (
    <div className={`${styles.shell} ${workbench ? styles.fullHeight : ''}`}>
      <header className={styles.header}>
        <NavLink to="/app" className={styles.brand}><span aria-hidden="true" />zeroloop</NavLink>
        <nav className={styles.nav} aria-label="Primary">
          <NavLink to="/app" end className={navClass}>
            Home
          </NavLink>
          <NavLink to="/app/workspaces" className={navClass}>
            Workspaces
          </NavLink>
          <NavLink to="/app/jobs" className={navClass}>
            Jobs
          </NavLink>
          {session.admin && <>
            <NavLink to="/app/status" className={navClass}>Status</NavLink>
            <NavLink to="/app/alerts" className={navClass}>Alerts</NavLink>
            <NavLink to="/app/admin" className={navClass}>Admin</NavLink>
          </>}
        </nav>
        <div className={styles.session}>
          <span className={styles.subject} title={session.Issuer}>
            {session.ID}
          </span>
          <button type="button" className={styles.logout} onClick={() => void logout()}>
            Log out
          </button>
        </div>
      </header>
      <main className={workbench ? styles.workbenchMain : styles.main}>
        <Outlet />
      </main>
    </div>
  )
}

function navClass({ isActive }: { isActive: boolean }) {
  return isActive ? `${styles.link} ${styles.active}` : styles.link
}
