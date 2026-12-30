import type { ToolCall, ToolRPC } from '../api'
import styles from './Workbench.module.css'

function seconds(ns: number) {
  if (ns > 0 && ns < 500_000) return '<0.001s'
  return (ns / 1e9).toFixed(3) + 's'
}

function Span({ label, ns }: { label: string; ns?: number }) {
  if (!ns || ns < 0) return null
  return <div className={styles.traceSpan}><span>{label}</span><b>{seconds(ns)}</b></div>
}

function Request({ label, rpc, peer = 'Worker' }: { label: string; rpc?: ToolRPC; peer?: string }) {
  if (!rpc) return null
  return <>
    <Span label={label + (rpc.count > 1 ? ' × ' + rpc.count : '')} ns={rpc.total} />
    {!!(rpc.server || rpc.store || rpc.wait) && <div className={styles.traceSteps}>
      <Span label={peer + ' → Center ≈'} ns={rpc.out} />
      <Span label="Center · handling / wait" ns={rpc.server} />
      <Span label="↳ Center ↔ Store" ns={rpc.store} />
      <Span label="↳ Awaiting job event" ns={rpc.wait} />
      <Span label={'Center → ' + peer + ' ≈'} ns={rpc.back} />
    </div>}
  </>
}

export function ToolTrace({ call }: { call: ToolCall }) {
  const t = call.trace
  const j = call.job_trace
  const e = j?.executor
  if (!t && !j) return null
  return <details className={styles.trace}>
    <summary>
      Trace
      {t?.model && <span>LLM <b>{seconds(t.model)}</b></span>}
      {t?.tool && <span>Tool <b>{seconds(t.tool)}</b></span>}
      {e?.execute && <span>Execution <b>{seconds(e.execute)}</b></span>}
    </summary>
    <div className={styles.traceGrid}>
      {t && <section>
        <h4>Worker</h4>
        <Span label="LLM · shared turn incl. retries" ns={t.model} />
        <Span label="Waiting for delivery" ns={t.queue} />
        <Request label="Worker ↔ Center · record start" rpc={t.history} />
        <Request label="Worker ↔ Center · check job" rpc={t.lookup} />
        <Span label="Seal and sign input" ns={t.seal} />
        <Request label="Worker ↔ Center · submit" rpc={t.submit} />
        <Request label="Worker ↔ Center · control" rpc={t.control} />
        <Span label="Store operation" ns={t.local} />
        <Request label="Worker ↔ Center · read / wait" rpc={t.read} />
        <Span label="Key service · read / decrypt" ns={t.open} />
        <Span label="Save tool result" ns={t.receipt} />
      </section>}
      {j && <section>
        <h4>Job</h4>
        <Span label="Store · awaiting dispatch" ns={j.queue} />
        <Span label="Center → Executor ≈" ns={e?.dispatch} />
        <Span label="Executor · verify and prepare" ns={e?.prepare} />
        <Span label="Executor · run" ns={e?.execute} />
        <Span label="Seal and save output" ns={e?.seal} />
        <Request label="Executor ↔ Center · upload logs" peer="Executor" rpc={e?.upload} />
        <Span label="Executor → Center · result ≈" ns={e?.return} />
        <div className={styles.traceSteps}>
          <Span label="Dispatch → receipt ACK" ns={j.ack} />
          <Span label="Dispatch → result at Store" ns={j.finish} />
        </div>
      </section>}
    </div>
    <small>≈ One-way estimates depend on clock sync. Repeated requests are grouped. Timings can overlap.</small>
  </details>
}
