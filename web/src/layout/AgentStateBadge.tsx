import type { AgentState } from './useAgentStates'
import styles from './Workbench.module.css'

export function AgentStateBadge({ state }: { state: AgentState }) {
  return <span className={styles.agentState} data-state={state}>{state}</span>
}
