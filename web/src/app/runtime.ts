/**
 * Runtime adapter — projects the RTK store into jcode-ui's RuntimeState and
 * binds the action bag. This is the single seam between the React app's state
 * layer and the reusable component library.
 *
 * Uses the module-level store singleton (the same one the <Provider> injects),
 * so actions can dispatch thunks directly. The runtime is stable for the app's
 * lifetime — memoized to a single instance.
 */

import { useMemo } from 'react'
import { createExternalStoreRuntime } from 'jcode-ui-core/runtime'
import type { ChatRuntime } from 'jcode-ui-core/runtime'
import { outbox } from './outbox'
import { store } from './store'
import type { RootState } from './store'
import {
  sendMessage,
  stopAgent,
  resolveApproval,
  resolveApprovalOption,
  submitAskUser,
  editMessage,
  uiActions,
} from './store'
import type { ChatImage, AskUserAnswer, QueuedMessage } from 'jcode-ui-core'

/** Referentially-stable empty queue for sessions without a stash (keeps the
 *  runtime selector from re-rendering on every store change). */
const EMPTY_QUEUE: QueuedMessage[] = []

/** Build the ChatRuntime once. The store singleton is stable, so the runtime
 *  is too. */
export function useChatRuntime(): ChatRuntime {
  return useMemo(() => {
    return createExternalStoreRuntime<RootState>({
      // The EnhancedStore satisfies the { getState, subscribe } contract.
      store: store as unknown as {
        getState: () => RootState
        subscribe: (listener: () => void) => () => void
      },
      select: (s) => ({
        items: s.chat.timeline,
        isRunning: s.chat.isRunning,
        tokenSnapshot: s.chat.tokenSnapshot,
        goal: s.chat.goal,
        todos: s.chat.todos,
        // The product host renders the durable queue with attachment actions.
        queued: EMPTY_QUEUE,
      }),
      actions: {
        sendMessage: (text, images) => store.dispatch(sendMessage({ text, images: images as ChatImage[] | undefined })),
        enqueueMessage: (text, images) => {
          void outbox.enqueue(store.getState().session.currentSessionId, { text, images })
        },
        removeQueuedMessage: (id) => {
          void outbox.change(store.getState().session.currentSessionId, id, 'remove')
        },
        stop: () => store.dispatch(stopAgent()),
        resolveApproval: (id, approved, approveAll) =>
          store.dispatch(resolveApproval({ id, approved, approveAll })),
        resolveApprovalOption: (id, optionId) =>
          store.dispatch(resolveApprovalOption({ id, optionId })),
        submitAskUser: (id, answers) =>
          store.dispatch(submitAskUser({ id, answers: answers as AskUserAnswer[] })).unwrap(),
        openSource: source => {
          const ref = (source as { citation?: import('../lib/types').Citation }).citation
          if (ref) store.dispatch(uiActions.inspectHistory({ sid: store.getState().session.currentSessionId, citation: ref }))
        },
        editMessage: (id, newText) => store.dispatch(editMessage({ id, text: newText })),
      },
    })
  }, [])
}
