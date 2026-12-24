import { Link } from 'react-router-dom'
import type { Login } from '../api'
import styles from './Page.module.css'
import chatStyles from './Chat.module.css'

type Props = {
  session: Login
}

export function Home({ session }: Props) {
  return (
    <section className={styles.page}>
      <h1 className={styles.title}>Signed in</h1>
      <p className={styles.lead}>
        Create a workspace and agent, open chat, and keep a Worker connected so replies reach the model.
      </p>
      <p className={styles.lead}>
        <Link className={chatStyles.link} to="/app/workspaces">
          Workspaces
        </Link>
        {session.admin && <>
          {' · '}
          <Link className={chatStyles.link} to="/app/admin">Admin</Link>
        </>}
      </p>
      <dl className={styles.meta}>
        <div>
          <dt>Subject</dt>
          <dd>{session.ID}</dd>
        </div>
        <div>
          <dt>Issuer</dt>
          <dd>{session.Issuer}</dd>
        </div>
      </dl>
    </section>
  )
}
