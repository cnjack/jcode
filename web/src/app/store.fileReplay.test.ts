import { expect, it } from 'vitest'
import { replayTimeline } from './store'

it('keeps a failed edit distinct from the successful retry on replay', () => {
  const items = replayTimeline([
    { type: 'tool_call', name: 'edit', tool_call_id: 'first', args: '{}' },
    { type: 'tool_result', name: 'edit', tool_call_id: 'first', error_code: 'file_conflict', error: 'Re-read file' },
    { type: 'tool_call', name: 'edit', tool_call_id: 'retry', args: '{}' },
    { type: 'tool_result', name: 'edit', tool_call_id: 'retry', output: 'Updated' },
  ], false).filter((entry) => entry.kind === 'tool')
  expect(items.map((it) => [it.data.status, it.data.errorCode])).toEqual([
    ['error', 'file_conflict'], ['done', undefined],
  ])
})
