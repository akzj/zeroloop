import { describe, expect, it } from 'vitest'
import type { ToolCall } from '../api'
import { toolCallProgress } from './toolCallProgress'

const call: ToolCall = { id: 'call', name: 'exec_command', state: 'completed', at: '2026-12-24T00:00:00Z' }

describe('tool call job progress', () => {
  it.each([
    ['pending', 'Queued', true],
    ['claimed', 'Dispatching', true],
    ['accepted', 'Running', true],
    ['finished', 'Completed', false],
    ['cancelled', 'Cancelled', false],
    ['result_unknown', 'Result unknown', false],
  ])('presents %s even after the enclosing tool returned', (job_state, state, active) => {
    expect(toolCallProgress({ ...call, job_state })).toMatchObject({ state, active })
  })

  it('keeps a finished job distinct from a failed tool', () => {
    expect(toolCallProgress({ ...call, job_state: 'finished', job_exit_code: 7 })).toEqual({
      state: 'Completed', active: false, failed: true,
    })
    expect(toolCallProgress({ ...call, state: 'failed' })).toEqual({
      state: 'Failed', active: false, failed: true,
    })
  })
})
