import type { RootState } from './store'

export function selectPreviewingConversation(state: RootState): boolean {
  return (state.conversationLoad?.phase ?? 'idle') !== 'idle'
}

/**
 * The task chrome belongs to a real conversation, not the fresh-task welcome
 * screen. A newly allocated session id is not enough: the backend assigns one
 * before the first message, while the task remains intentionally unpersisted.
 */
export function selectShowSessionChrome(state: RootState): boolean {
  // The preview owns its title. The committed task remains active until focus
  // succeeds, so its actions must not appear above a different transcript.
  if (state.ui.activeView !== 'chat' || selectPreviewingConversation(state)) return false

  const sessionId = state.session.currentSessionId
  const hasPersistedSession = !!sessionId && (
    state.session.tasks.some((task) => task.uuid === sessionId) ||
    state.session.sessions.some((session) => session.uuid === sessionId)
  )

  return (
    state.chat.sessionLoading ||
    state.chat.isRunning ||
    state.chat.timeline.length > 0 ||
    hasPersistedSession
  )
}
