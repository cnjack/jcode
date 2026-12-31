import { expect, it } from 'vitest'
import { chatActions, replayTimeline, store } from './store'

it('deduplicates a delayed HTTP acknowledgement and WS echo against journal replay', () => {
  store.dispatch(chatActions.setTimeline(replayTimeline([
    { type: 'user', content: 'same', receipt: { key: 'one' } },
    { type: 'user', content: 'same', receipt: { key: 'two' } },
  ], false)))
  for (const id of ['one', 'two', 'two']) {
    store.dispatch(chatActions.addMessage({ id, role: 'user', content: 'same' }))
  }
  expect(store.getState().chat.timeline).toHaveLength(2)
  store.dispatch(chatActions.clearChat())
})
