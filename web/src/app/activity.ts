import type { ThreadItem, ToolCall } from 'jcode-ui-core'
import type { Activity, ActivityStep } from '../lib/types'
import { extractToolDisplayInfo } from '../lib/toolInfo'

export type Delegation = ToolCall & { activityID?: string }

export const finished = (a: Activity) => ['completed', 'failed', 'stopped'].includes(a.status)

interface ActivityState {
  activities: Activity[]
  timeline: ThreadItem[]
}

export function applyActivity(state: ActivityState, task: Activity, step?: ActivityStep) {
  if (!task.id) return
  const index = state.activities.findIndex(a => a.id === task.id)
  const previous = state.activities[index]
  // A reconnect snapshot can race a live update. Monotonic versions belong
  // to individual children, never to display names or a whole session.
  const stale = previous && (previous.sequence > task.sequence || (finished(previous) && !finished(task)))
  if (stale && !step && !task.recent?.length) return
  const next: Activity = { ...(stale ? previous : task) }
  // A newer token update may arrive before the preceding tool event. Merge
  // missing steps independently, preserving a result over a delayed start.
  const steps = new Map((previous?.recent ?? []).map(item => [item.index, item]))
  for (const incoming of [...(task.recent ?? []), ...(step ? [step] : [])]) {
    const existing = steps.get(incoming.index)
    if (!existing || (incoming.id === existing.id && incoming.done && !existing.done)) {
      steps.set(incoming.index, incoming)
    }
  }
  if (steps.size) next.recent = Array.from(steps.values()).sort((a, b) => a.index - b.index).slice(-32)
  if (index === -1) state.activities.push(next)
  else state.activities[index] = next
  if (state.activities.length > 64) {
    const old = state.activities.findIndex(finished)
    if (old >= 0) state.activities.splice(old, 1)
  }
  attachActivity(state.timeline, next)
}

/** Never use the last running card as a proxy for the parent. A step may
 * precede the parent tool row, so retain it in the same bounded snapshot
 * used on reconnect. An existing binding also handles a reused call ID. */
export function attachActivity(timeline: ThreadItem[], task: Activity) {
  if (task.kind !== 'subagent' || task.parent_id || !task.call_id) return
  let target: Delegation | undefined
  let candidate: Delegation | undefined
  let count = 0
  for (let i = timeline.length - 1; i >= 0; i--) {
    const item = timeline[i]
    if (item.kind !== 'tool' || item.data.name !== 'subagent' || item.data.toolCallID !== task.call_id) continue
    const tool = item.data as Delegation
    if (tool.activityID === task.id) {
      target = tool
      break
    }
    if (!tool.activityID && tool.status === 'running' && !finished(task)) {
      candidate = tool
      count++
    }
  }
  if (!target && count === 1) target = candidate
  if (!target) return
  target.activityID = task.id
  if (!task.recent?.length) return
  target.children = task.recent.map(s => ({
    id: task.id + '/' + s.index,
    toolCallID: s.id,
    name: s.name,
    args: s.args,
    status: s.done ? 'done' : finished(task) ? 'error' : 'running',
    timestamp: Date.parse(task.started),
    displayInfo: extractToolDisplayInfo(s.name, s.args),
  }))
}
