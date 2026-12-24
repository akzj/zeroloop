import type { ToolCall } from '../api'

export function toolCallProgress(call: ToolCall) {
  switch (call.job_state) {
    case 'pending': return { state: 'Queued', active: true, failed: false }
    case 'claimed': return { state: 'Dispatching', active: true, failed: false }
    case 'accepted': return { state: 'Running', active: true, failed: false }
    case 'finished': return { state: 'Completed', active: false, failed: (call.job_exit_code ?? 0) !== 0 }
    case 'cancelled': return { state: 'Cancelled', active: false, failed: false }
    case 'result_unknown': return { state: 'Result unknown', active: false, failed: true }
    default:
      if (call.state === 'running') return { state: 'Calling tool', active: true, failed: false }
      if (call.state === 'failed') return { state: 'Failed', active: false, failed: true }
      return { state: 'Completed', active: false, failed: false }
  }
}
