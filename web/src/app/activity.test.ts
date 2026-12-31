import { describe, expect, it } from 'vitest'
import type { ThreadItem, ToolCall } from 'jcode-ui-core'
import type { Activity } from '../lib/types'
import { applyActivity, attachActivity } from './activity'
import { chatActions, replayTimeline, store } from './store'

const task = (id: string, sequence = 1): Activity => ({
  id, call_id: id, kind: 'subagent', name: 'review', sequence, status: 'running', started: '2026-01-02T11:00:00Z',
})
const step = (file: string, done = false) => ({
  id: 'shared', index: 1, name: 'read', args: JSON.stringify({ file_path: file }), done,
})
function card(id: string): ToolCall {
  return { id, name: 'subagent', args: '{}', toolCallID: id, timestamp: 0, status: 'running' }
}
function state(...rows: ToolCall[]) {
  const timeline: ThreadItem[] = rows.map((data, seq) => ({ kind: 'tool', seq, data }))
  return { timeline, activities: [] as Activity[] }
}

describe('session activity', () => {
  it('associates same-name agents and identical tool IDs only with the correct parent', () => {
    const a = card('a'), b = card('b')
    const s = state(a, b)
    applyActivity(s, task('b'), step('b.txt'))
    applyActivity(s, task('a'), step('a.txt'))
    applyActivity(s, task('b', 2), step('b.txt', true))
    expect(b.children?.[0]).toMatchObject({ status: 'done', args: step('b.txt').args })
    expect(a.children?.[0]).toMatchObject({ status: 'running', args: step('a.txt').args })
  })
  it('retains early steps, ignores duplicates and rejects stale snapshots', () => {
    const s = state()
    applyActivity(s, task('a', 2), step('early.txt', true))
    applyActivity(s, task('a', 2), step('early.txt', true))
    const row = card('a')
    s.timeline.push({ kind: 'tool', seq: 1, data: row })
    attachActivity(s.timeline, s.activities[0])
    applyActivity(s, { ...task('a', 3), status: 'completed' })
    applyActivity(s, task('a', 1), step('stale.txt'))
    expect(s.activities[0].status).toBe('completed')
    expect(row.children).toHaveLength(1)
    expect(row.children?.[0]).toMatchObject({ status: 'done', args: step('early.txt').args })
  })
  it('does not guess when a prior event has no ID or two occurrences are ambiguous', () => {
    const a = card('a'), b = card('a')
    const s = state(a, b)
    applyActivity(s, task('a'), step('ambiguous'))
    applyActivity(s, { ...task('b'), call_id: undefined }, step('unknown'))
    expect(a.children).toBeUndefined()
    expect(b.children).toBeUndefined()
  })
})

it('recovers missing steps behind newer token and terminal events', () => {
  const row = card('parent')
  const s = state(row)
  applyActivity(s, task('parent', 1))
  applyActivity(s, { ...task('parent', 8), steps: 2, tokens: 400, status: 'completed' })
  applyActivity(s, task('parent', 6), { ...step('second', true), index: 2 })
  applyActivity(s, { ...task('parent', 3), recent: [step('first', true)] })
  applyActivity(s, task('parent', 2), step('first'))
  expect(s.activities[0]).toMatchObject({ status: 'completed', sequence: 8, tokens: 400 })
  expect(row.children?.map(item => item.args)).toEqual([step('first').args, step('second').args])
  expect(row.children?.map(item => item.status)).toEqual(['done', 'done'])
})

it('binds a completed child when the released parent carries an explicit ID', () => {
  const s = state()
  applyActivity(s, { ...task('fast', 4), call_id: 'repeated', status: 'completed' }, step('fast.txt', true))
  const old = card('repeated')
  const released = { ...card('repeated'), activityID: 'fast' }
  s.timeline.push({ kind: 'tool', seq: 1, data: old }, { kind: 'tool', seq: 2, data: released })
  attachActivity(s.timeline, s.activities[0])
  expect(old.children).toBeUndefined()
  expect(released.children?.[0].args).toBe(step('fast.txt').args)
})

it('correlates an async launch receipt when the worker starts after another occurrence of the same call ID', () => {
  const timeline = replayTimeline([
    { type: 'tool_call', name: 'subagent', tool_call_id: 'a' },
    { type: 'tool_result', name: 'subagent', tool_call_id: 'a', output: 'Background task started: sub_fast\nUse task_get' },
    { type: 'tool_call', name: 'subagent', tool_call_id: 'a' },
    { type: 'subagent_start', tool_call_id: 'a', subagent_id: 'sub_fast' },
    { type: 'subagent_start', tool_call_id: 'a', subagent_id: 'sub_other' },
  ], true)
  attachActivity(timeline, { ...task('sub_fast'), call_id: 'a', recent: [step('first')] })
  const cards = timeline.flatMap(row => row.kind === 'tool' ? [row.data] : [])
  expect(cards[0].children?.[0].args).toBe(step('first').args)
  expect(cards[1].children).toBeUndefined()
})

it('removes stale entries without losing concurrent events or advancing a stale 404', () => {
  store.dispatch(chatActions.clearChat())
  for (const entry of [task('a'), task('b'), task('b', 2), task('c')]) {
    store.dispatch(chatActions.activityReceived({ task: entry }))
  }
  store.dispatch(chatActions.activitiesLoaded({ tasks: [], known: { a: 1, b: 1 } }))
  store.dispatch(chatActions.activityExpired({ id: 'b', sequence: 1 }))
  expect(store.getState().chat.activities.map(t => t.id).sort()).toEqual(['b', 'c'])
  store.dispatch(chatActions.activityExpired({ id: 'b', sequence: 2 }))
  expect(store.getState().chat.activities.map(t => t.id)).toEqual(['c'])
  store.dispatch(chatActions.clearChat())
})
