import { describe, expect, it } from 'vitest'
import type { ToolCall } from '../api'
import { jobIntent, toolCallProgress } from './toolCallProgress'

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

  it('reports a nonzero exit code as failed', () => {
    expect(toolCallProgress({ ...call, job_state: 'finished', job_exit_code: 7 })).toEqual({
      state: 'Failed', active: false, failed: true,
    })
    expect(toolCallProgress({ ...call, state: 'failed' })).toEqual({
      state: 'Failed', active: false, failed: true,
    })
  })
})

it('requires explicit confirmation and preserves uncertain results', () => {
  const requested = { ...call, job_cancel_requested: true }
  expect(toolCallProgress({ ...requested, job_state: 'accepted' }).state).toBe('Cancelling')
  expect(toolCallProgress({ ...requested, job_state: 'result_unknown' }).state).toBe('Result unknown')
  expect(toolCallProgress({ ...requested, job_state: 'finished', job_exit_code: 130 }).state).toBe('Failed')
  expect(toolCallProgress({ ...requested, job_state: 'finished', job_cancelled: true }).state).toBe('Cancelled')
})

it.each(['read_job', 'query_job_output', 'cancel_job'])('%s has its own lifecycle', name => {
  const query = { ...call, name, job_state: 'accepted' }
  expect(toolCallProgress(query)).toEqual({ state: 'Completed', active: false, failed: false })
  expect(toolCallProgress({ ...query, state: 'failed' }).state).toBe('Failed')
  expect(toolCallProgress({ ...query, state: 'running', job_timed_out: true }).state).toBe('Calling tool')
})

it.each(['read_file', 'edit_file'])('%s follows its own job', name => {
  expect(toolCallProgress({ ...call, name, job_state: 'accepted' }).state).toBe('Running')
})

it('keeps the original job intent separate from later operations', () => {
  const submit = { ...call, job_id: 'job', intent: 'Run tests' }
  const cancel = { ...submit, id: 'cancel', name: 'cancel_job', intent: 'Stop stale tests' }
  expect(jobIntent([cancel, submit], 'job')).toBe('Run tests')
  expect(jobIntent([cancel], 'job')).toBeUndefined()
})
