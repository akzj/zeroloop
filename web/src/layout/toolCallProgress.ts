import type { ToolCall } from '../api'

export function jobProgress(state?: string, requested?: boolean, cancelled?: boolean, exitCode?: number) {
  if (state === 'finished' && cancelled) return { state: 'Cancelled', active: false, failed: false }
  if (requested && ['pending', 'claimed', 'accepted'].includes(state ?? '')) {
    return { state: 'Cancelling', active: true, failed: false }
  }
  switch (state) {
    case 'pending': return { state: 'Queued', active: true, failed: false }
    case 'claimed': return { state: 'Dispatching', active: true, failed: false }
    case 'accepted': return { state: 'Running', active: true, failed: false }
    case 'finished': return { state: exitCode ? 'Failed' : 'Completed', active: false, failed: !!exitCode }
    case 'cancelled': return { state: 'Cancelled', active: false, failed: false }
    case 'result_unknown': return { state: 'Result unknown', active: false, failed: true }
  }
}

export function targetJobProgress(call: ToolCall) {
  if (call.job_timed_out) return { state: 'Timed out', active: false, failed: true }
  return jobProgress(call.job_state, call.job_cancel_requested, call.job_cancelled, call.job_exit_code)
}

export function ownsJob(call: ToolCall) {
  return ['exec_command', 'read_file', 'edit_file'].includes(call.name)
}

export function jobIntent(calls: ToolCall[], id: string) {
  return calls.find(call => call.job_id === id && ownsJob(call) && call.intent)?.intent
}

export function toolCallProgress(call: ToolCall) {
  if (ownsJob(call)) {
    const job = targetJobProgress(call)
    if (job) return job
  }
  if (call.state === 'running') return { state: 'Calling tool', active: true, failed: false }
  if (call.state === 'failed') return { state: 'Failed', active: false, failed: true }
  return { state: 'Completed', active: false, failed: false }
}
