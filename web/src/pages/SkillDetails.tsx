import type { Agent, AgentSnapshot } from '../api'
import css from './Monitor.module.css'

export function SkillDetails({ agent, snapshot }: { agent: Agent; snapshot?: AgentSnapshot }) {
  const skill = agent.system_skill
  const release = skill && skill.name + ' v' + skill.version
  const last = snapshot?.last_skill
  return <details className={css.skill}>
    <summary>System skill · {release ?? 'None configured'}</summary>
    <p>Last successful inference on this Worker · {last ?? 'No skill confirmed'}</p>
    {last && release !== last && <p className={css.warning}>Current configuration differs from the last inference.</p>}
    {skill && <>
      <p><strong>Changes in v{skill.version}</strong> · {skill.changes}</p>
      <pre>{skill.text}</pre>
    </>}
  </details>
}
