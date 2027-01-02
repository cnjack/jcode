import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { SessionActivationResponse, SessionEntry } from '../lib/types'
import { i18n } from '../i18n'
import { api } from '../lib/api'
import { sessionControls } from '../lib/sessionControl'
import { selectPreviewingConversation, selectShowSessionChrome, selectSwitchingConversation } from './selectors'
import {
  cancelConversationLoad,
  continueConversationLoad,
  conversationLoadActions,
  conversationLoadTimeouts,
  chatActions,
  loadSession,
  openConversation,
  sessionActions,
  startNewChat,
  startFreshChat,
  startScratchChat,
  store,
} from './store'
import { outbox } from './outbox'
import { createWSHandlers } from './wsBridge'

beforeEach(async () => {
  await store.dispatch(cancelConversationLoad())
  store.dispatch(chatActions.clearChat())
  store.dispatch(sessionActions.setCurrentSession(''))
  store.dispatch(sessionActions.setProjectPath(''))
  store.dispatch(sessionActions.setWorkspaceKind('project'))
})

afterEach(async () => {
  await store.dispatch(cancelConversationLoad())
  store.dispatch(conversationLoadActions.reset())
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function activation(sessionID: string, project = '/workspace', focused = true): SessionActivationResponse {
  return {
    status: 'ready',
    session_id: sessionID,
    kind: project.startsWith('ssh://') ? 'ssh' : 'local',
    pwd: project.startsWith('ssh://') ? '/workspace' : project,
    project,
    workspace_key: project,
    provider: 'openai',
    model: 'test-model',
    agent: '',
    mode: 'approval',
    running: false,
    activated: true,
    focused,
  }
}

function history(content: string): SessionEntry[] {
  return [{ type: 'user', content, timestamp: '2026-08-12T00:00:00Z' }]
}

function mockFollowUpAPIs() {
  vi.spyOn(api, 'goal').mockResolvedValue(null)
  vi.spyOn(api, 'todos').mockResolvedValue([])
  vi.spyOn(api, 'askPending').mockResolvedValue([])
  vi.spyOn(api, 'approvalPending').mockResolvedValue([])
  vi.spyOn(api, 'sessions').mockResolvedValue([])
  vi.spyOn(api, 'tasks').mockResolvedValue([])
  vi.spyOn(api, 'projects').mockResolvedValue([])
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((done, fail) => { resolve = done; reject = fail })
  return { promise, resolve, reject }
}

describe('conversation loading state', () => {
  it('ignores history and errors from an older navigation request', () => {
    store.dispatch(conversationLoadActions.begin({
      requestId: 'old',
      target: { uuid: 'session-old', project: '/old' },
    }))
    store.dispatch(conversationLoadActions.begin({
      requestId: 'new',
      target: { uuid: 'session-new', project: '/new' },
    }))

    store.dispatch(conversationLoadActions.historyReady({ requestId: 'old', timeline: [] }))
    store.dispatch(conversationLoadActions.failed({ requestId: 'old', error: 'stale failure' }))

    expect(store.getState().conversationLoad).toMatchObject({
      requestId: 'new',
      phase: 'loading',
      historyStatus: 'loading',
      error: '',
    })
  })

  it('uses atomic activation and never resumes through the legacy new-session endpoint', async () => {
    mockFollowUpAPIs()
    vi.spyOn(api, 'session').mockResolvedValue(history('atomic history'))
    const activate = vi.spyOn(api, 'activateSession').mockImplementation((request) =>
      Promise.resolve(activation('session-atomic', '/workspace', !!request.focus)))
    const legacy = vi.spyOn(api, 'newSession')
    const connect = vi.spyOn(api, 'remoteConnect')

    await store.dispatch(openConversation({ uuid: 'session-atomic', project: '/workspace' }))

    expect(activate).toHaveBeenNthCalledWith(1, {
      session_id: 'session-atomic', project_path: '/workspace', focus: false,
    }, expect.any(AbortSignal))
    expect(activate).toHaveBeenNthCalledWith(2, {
      session_id: 'session-atomic', project_path: '/workspace', focus: true,
    }, expect.any(AbortSignal))
    expect(legacy).not.toHaveBeenCalled()
    expect(connect).not.toHaveBeenCalled()
    expect(store.getState().session.currentSessionId).toBe('session-atomic')
    expect(store.getState().chat.timeline[0]).toMatchObject({
      kind: 'message', data: { role: 'user', content: 'atomic history' },
    })
  })

  it('preserves the empty folder notice from preparation through focus of the same chat', async () => {
    mockFollowUpAPIs()
    vi.spyOn(api, 'session').mockResolvedValue(history('saved message'))
    vi.spyOn(api, 'activateSession').mockImplementation(async (request) => ({
      ...activation('recorded', '/scratch', !!request.focus),
      workspace_kind: 'scratch' as const,
      scratch_recreated: !request.focus,
    }))

    await store.dispatch(openConversation({ uuid: 'recorded', project: '/scratch', workspaceKind: 'scratch' }))

    expect(store.getState().conversationLoad.phase).toBe('idle')
    expect(store.getState().session.currentSessionId).toBe('recorded')
    expect(store.getState().chat.timeline).toMatchObject([
      { kind: 'message', data: { role: 'user', content: 'saved message' } },
      { kind: 'message', data: { role: 'system', level: 'notice', content: i18n.t('workspace.scratchRecreated') } },
    ])
  })

  it.each(['history', 'focus'])('retains a missing-folder notice through a failed %s attempt', async (failure) => {
    mockFollowUpAPIs()
    const session = vi.spyOn(api, 'session').mockResolvedValue(history('saved message'))
    if (failure === 'history') session.mockRejectedValueOnce(new Error('history unavailable'))
    const response = { ...activation('retry', '/scratch', false), workspace_kind: 'scratch' as const }
    const activate = vi.spyOn(api, 'activateSession')
      .mockResolvedValueOnce({ ...response, scratch_recreated: true })
      .mockImplementation(async (request) => ({ ...response, focused: !!request.focus }))
    if (failure === 'focus') activate.mockRejectedValueOnce(new Error('focus unavailable'))

    await store.dispatch(openConversation({ uuid: 'retry', project: '/scratch', workspaceKind: 'scratch' }))
    const { phase, requestId } = store.getState().conversationLoad
    expect(phase).toBe('error')
    expect(store.getState().chat.timeline).toHaveLength(0)
    await store.dispatch(continueConversationLoad({ requestId }))
    expect(store.getState().conversationLoad.phase).toBe('idle')
    expect(store.getState().chat.timeline).toMatchObject([
      { kind: 'message', data: { role: 'user', content: 'saved message' } },
      { kind: 'message', data: { role: 'system', level: 'notice', content: i18n.t('workspace.scratchRecreated') } },
    ])
  })

  it('binds an authenticated SSH connection directly to the requested session', async () => {
    mockFollowUpAPIs()
    const project = 'ssh://root@example.com/workspace'
    vi.spyOn(api, 'session').mockResolvedValue(history('remote history'))
    const activate = vi.spyOn(api, 'activateSession')
      .mockRejectedValueOnce(Object.assign(new Error('authentication required'), {
        status: 409,
        code: 'ssh_auth_required',
        body: { code: 'ssh_auth_required', error: 'authentication required', retryable: true, kind: 'ssh' },
      }))
      .mockResolvedValueOnce(activation('session-ssh', project, true))
    vi.spyOn(api, 'remoteConnect').mockResolvedValue({
      connection_id: 'connection-1', remote_pwd: '/root', platform: 'linux',
    })
    const bind = vi.spyOn(api, 'remoteBind').mockResolvedValue({
      ...activation('session-ssh', project, false),
      status: 'ready',
      kind: 'ssh',
      label: project,
      name: 'workspace',
      host: 'example.com',
      user: 'root',
      port: 22,
      remote_path: '/workspace',
    })

    await store.dispatch(openConversation({ uuid: 'session-ssh', project }))
    expect(store.getState().conversationLoad.phase).toBe('awaiting_auth')

    await store.dispatch(continueConversationLoad({
      requestId: store.getState().conversationLoad.requestId,
      credentials: { authMethod: 'password', password: 'secret' },
    }))

    expect(bind).toHaveBeenCalledWith(
      'connection-1',
      '/workspace',
      { session_id: 'session-ssh', focus: false },
      expect.any(AbortSignal),
    )
    expect(activate).toHaveBeenLastCalledWith({
      session_id: 'session-ssh', project_path: project, focus: true,
    }, expect.any(AbortSignal))
    expect(store.getState().session.currentSessionId).toBe('session-ssh')
    expect(store.getState().session.projectPath).toBe(project)
  })

  it('pins the displayed host-key fingerprint into the trust retry', async () => {
    mockFollowUpAPIs()
    const project = 'ssh://root@example.com/workspace'
    vi.spyOn(api, 'session').mockResolvedValue(history('trusted history'))
    vi.spyOn(api, 'activateSession')
      .mockRejectedValueOnce(Object.assign(new Error('unknown host key'), {
        status: 409,
        code: 'ssh_host_key_unknown',
        body: {
          code: 'ssh_host_key_unknown',
          error: 'unknown host key',
          host: 'example.com',
          fingerprint: 'SHA256:shown-to-user',
          key_type: 'ssh-ed25519',
        },
      }))
      .mockResolvedValueOnce(activation('session-trusted', project, true))
    const connect = vi.spyOn(api, 'remoteConnect').mockResolvedValue({
      connection_id: 'connection-trusted', remote_pwd: '/root', platform: 'linux',
    })
    vi.spyOn(api, 'remoteBind').mockResolvedValue({
      ...activation('session-trusted', project, false),
      status: 'ready',
      kind: 'ssh',
      label: project,
      name: 'workspace',
      host: 'example.com',
      user: 'root',
      port: 22,
      remote_path: '/workspace',
    })

    await store.dispatch(openConversation({ uuid: 'session-trusted', project }))
    expect(store.getState().conversationLoad.hostKey?.fingerprint).toBe('SHA256:shown-to-user')
    await store.dispatch(continueConversationLoad({
      requestId: store.getState().conversationLoad.requestId,
      acceptHostKey: true,
    }))

    expect(connect).toHaveBeenCalledWith(expect.objectContaining({
      accept_host_key: true,
      host_key_fingerprint: 'SHA256:shown-to-user',
      auth_method: undefined,
      key_path: undefined,
    }), expect.any(AbortSignal))
  })

  it('retains explicitly submitted credentials across a host-key confirmation retry', async () => {
    mockFollowUpAPIs()
    const project = 'ssh://dev@example.com/workspace'
    vi.spyOn(api, 'session').mockResolvedValue(history('credentialed history'))
    vi.spyOn(api, 'activateSession')
      .mockRejectedValueOnce(Object.assign(new Error('authentication required'), {
        status: 409,
        code: 'ssh_auth_required',
        body: { code: 'ssh_auth_required', error: 'authentication required', retryable: true, kind: 'ssh' },
      }))
      .mockResolvedValueOnce(activation('session-credentialed', project, true))
    const connect = vi.spyOn(api, 'remoteConnect')
      .mockRejectedValueOnce(Object.assign(new Error('unknown host key'), {
        status: 409,
        code: 'ssh_host_key_unknown',
        body: {
          code: 'ssh_host_key_unknown',
          error: 'unknown host key',
          host: 'example.com',
          fingerprint: 'SHA256:credentialed-host',
          key_type: 'ssh-ed25519',
        },
      }))
      .mockResolvedValueOnce({
        connection_id: 'connection-credentialed', remote_pwd: '/root', platform: 'linux',
      })
    vi.spyOn(api, 'remoteBind').mockResolvedValue({
      ...activation('session-credentialed', project, false),
      status: 'ready',
      kind: 'ssh',
      label: project,
      name: 'workspace',
      host: 'example.com',
      user: 'dev',
      port: 22,
      remote_path: '/workspace',
    })

    await store.dispatch(openConversation({ uuid: 'session-credentialed', project }))
    const requestId = store.getState().conversationLoad.requestId
    await store.dispatch(continueConversationLoad({
      requestId,
      credentials: { authMethod: 'key', keyPath: '~/.ssh/id_ed25519', passphrase: 'secret phrase' },
    }))
    expect(store.getState().conversationLoad.phase).toBe('awaiting_host_key')

    await store.dispatch(continueConversationLoad({ requestId, acceptHostKey: true }))

    expect(connect).toHaveBeenNthCalledWith(2, expect.objectContaining({
      auth_method: 'key',
      key_path: '~/.ssh/id_ed25519',
      passphrase: 'secret phrase',
      accept_host_key: true,
      host_key_fingerprint: 'SHA256:credentialed-host',
    }), expect.any(AbortSignal))
    expect(store.getState().session.currentSessionId).toBe('session-credentialed')
  })

  it('keeps the current transcript through preparation and publishes no empty timeline', async () => {
    mockFollowUpAPIs()
    store.dispatch(sessionActions.setCurrentSession('first'))
    store.dispatch(chatActions.addMessage({ role: 'user', content: 'old' }))
    const old = store.getState().chat.timeline
    const focused = deferred<SessionActivationResponse>()
    vi.spyOn(api, 'session').mockResolvedValue(history('new'))
    vi.spyOn(api, 'activateSession').mockImplementation(({ focus }) =>
      focus ? focused.promise : Promise.resolve(activation('next', '/workspace', false)))
    const refresh = vi.spyOn(sessionControls, 'refresh')
    const empty = vi.fn()
    const unsubscribe = store.subscribe(() => {
      if (!store.getState().chat.timeline.length) empty()
    })
    try {
      const loading = store.dispatch(openConversation({ uuid: 'next', project: '/workspace' }))
      await vi.waitFor(() => expect(store.getState().conversationLoad.historyStatus).toBe('ready'))
      const state = store.getState()
      expect(selectSwitchingConversation(state)).toBe(true)
      expect(selectShowSessionChrome(state)).toBe(true)
      expect(selectPreviewingConversation(state)).toBe(false)
      expect(state.chat.timeline).toBe(old)
      expect(refresh).not.toHaveBeenCalled()
      focused.resolve(activation('next'))
      await loading
      expect(refresh).toHaveBeenCalledWith('next')
      expect(store.getState().chat.timeline).toBe(state.conversationLoad.previewTimeline)
      expect(store.getState().session.currentSessionId).toBe('next')
      expect(empty).not.toHaveBeenCalled()
    } finally {
      unsubscribe()
    }
  })

  it('does not publish a superseded session when its control response arrives late', async () => {
    mockFollowUpAPIs()
    vi.spyOn(api, 'session').mockImplementation(async id => history(id))
    vi.spyOn(api, 'activateSession').mockImplementation(async req => activation(req.session_id))
    const control = deferred<undefined>()
    const refresh = vi.spyOn(sessionControls, 'refresh').mockReturnValueOnce(control.promise)
    const older = store.dispatch(openConversation({ uuid: 'old', project: '/workspace' }))
    await vi.waitFor(() => expect(refresh).toHaveBeenCalledWith('old'))
    await store.dispatch(openConversation({ uuid: 'new', project: '/workspace' }))
    control.resolve(undefined)
    await older
    expect(store.getState().session.currentSessionId).toBe('new')
    expect(store.getState().chat.timeline[0]).toMatchObject({ data: { content: 'new' } })
  })

  it('never lets a late older request replace the newest conversation', async () => {
    mockFollowUpAPIs()
    const historyA = deferred<SessionEntry[]>()
    const activationA = deferred<SessionActivationResponse>()
    vi.spyOn(api, 'session').mockImplementation((id) => id === 'session-a' ? historyA.promise : Promise.resolve(history('B')))
    vi.spyOn(api, 'activateSession').mockImplementation((request) => request.session_id === 'session-a'
      ? activationA.promise
      : Promise.resolve(activation('session-b', '/b')))

    const older = store.dispatch(openConversation({ uuid: 'session-a', project: '/a' }))
    await store.dispatch(openConversation({ uuid: 'session-b', project: '/b' }))
    expect(store.getState().session.currentSessionId).toBe('session-b')

    activationA.resolve(activation('session-a', '/a'))
    historyA.resolve(history('A arrived late'))
    await older

    expect(store.getState().session.currentSessionId).toBe('session-b')
    expect(store.getState().chat.timeline[0]).toMatchObject({ data: { content: 'B' } })
  })

  it('turns bounded request deadlines into a retryable page instead of endless loading', async () => {
    vi.useFakeTimers()
    const aborting = <T>(signal?: AbortSignal) => new Promise<T>((_resolve, reject) => {
      signal?.addEventListener('abort', () => reject(signal.reason || new DOMException('Aborted', 'AbortError')), { once: true })
    })
    vi.spyOn(api, 'session').mockImplementation((_id, signal) => aborting<SessionEntry[]>(signal))
    vi.spyOn(api, 'activateSession').mockImplementation((_request, signal) => aborting<SessionActivationResponse>(signal))

    const opening = store.dispatch(openConversation({ uuid: 'session-timeout', project: '/slow' }))
    await vi.advanceTimersByTimeAsync(conversationLoadTimeouts.historyMs)
    expect(store.getState().conversationLoad.historyStatus).toBe('error')

    await vi.advanceTimersByTimeAsync(conversationLoadTimeouts.activationMs - conversationLoadTimeouts.historyMs)
    await opening
    expect(store.getState().conversationLoad).toMatchObject({
      phase: 'error',
      environmentStatus: 'error',
    })
  })

  it('does not focus the prepared environment when history cannot be loaded', async () => {
    vi.spyOn(api, 'session').mockRejectedValue(new Error('history unavailable'))
    const activate = vi.spyOn(api, 'activateSession').mockResolvedValue(
      activation('session-history-error', '/workspace', false),
    )

    await store.dispatch(openConversation({ uuid: 'session-history-error', project: '/workspace' }))

    expect(activate).toHaveBeenCalledTimes(1)
    expect(activate).toHaveBeenCalledWith({
      session_id: 'session-history-error', project_path: '/workspace', focus: false,
    }, expect.any(AbortSignal))
    expect(store.getState().conversationLoad).toMatchObject({
      phase: 'error',
      issue: 'history',
      historyStatus: 'error',
      environmentStatus: 'ready',
      retryable: true,
    })
  })

  it('preserves backend non-retryable activation errors for the loading page', async () => {
    vi.spyOn(api, 'session').mockResolvedValue(history('stale conversation'))
    vi.spyOn(api, 'activateSession').mockRejectedValue(Object.assign(new Error('conversation not found'), {
      status: 404,
      code: 'conversation_not_found',
      body: { code: 'conversation_not_found', error: 'conversation not found', retryable: false },
    }))

    await store.dispatch(openConversation({ uuid: 'missing-session', project: '/workspace' }))

    expect(store.getState().conversationLoad).toMatchObject({
      phase: 'error',
      errorCode: 'conversation_not_found',
      retryable: false,
      environmentStatus: 'error',
    })
  })

  it('cancels an in-flight conversation navigation before creating a new chat', async () => {
    const prepared = deferred<SessionActivationResponse>()
    vi.spyOn(api, 'session').mockResolvedValue(history('old target'))
    vi.spyOn(api, 'activateSession').mockReturnValue(prepared.promise)
    vi.spyOn(api, 'newSession').mockResolvedValue({ status: 'ok', session_id: 'brand-new' })

    const opening = store.dispatch(openConversation({ uuid: 'old-target', project: '/old' }))
    await vi.waitFor(() => expect(store.getState().conversationLoad.historyStatus).toBe('ready'))
    await store.dispatch(startNewChat())
    prepared.resolve(activation('old-target', '/old', false))
    await opening

    expect(store.getState().conversationLoad.phase).toBe('idle')
    expect(store.getState().session.currentSessionId).toBe('brand-new')
    expect(store.getState().chat.timeline).toEqual([])
  })

  it('cold boot replaces a previously selected conversation with a fresh task', async () => {
    store.dispatch(sessionActions.setCurrentSession('previous-session'))
    store.dispatch(sessionActions.setProjectPath('/workspace'))
    store.dispatch(chatActions.addMessage({ role: 'assistant', content: 'old conversation' }))
    const create = vi.spyOn(api, 'newSession').mockResolvedValue({
      status: 'ok',
      session_id: 'fresh-on-boot',
      project: '/workspace',
      workspace_kind: 'project',
    })

    await store.dispatch(startFreshChat({ expectedSessionId: 'previous-session' })).unwrap()

    expect(create).toHaveBeenCalledWith(
      undefined,
      undefined,
      'project',
      '/workspace',
      { expectedSessionId: 'previous-session', requireIdle: false },
    )
    expect(store.getState().session.currentSessionId).toBe('fresh-on-boot')
    expect(store.getState().chat.timeline).toEqual([])
    expect(store.getState().conversationLoad.phase).toBe('idle')
  })

  it('cold boot fails closed instead of leaving an empty UI pointed at the old conversation', async () => {
    store.dispatch(sessionActions.setCurrentSession('previous-session'))
    store.dispatch(chatActions.addMessage({ role: 'assistant', content: 'old conversation' }))
    vi.spyOn(api, 'newSession').mockRejectedValue(new Error('cannot provision fresh task'))

    await expect(store.dispatch(startFreshChat({ expectedSessionId: 'previous-session' })).unwrap())
      .rejects.toThrow('cannot provision fresh task')

    expect(store.getState().session.currentSessionId).toBe('')
    expect(store.getState().chat.timeline).toEqual([])
  })

  it('surfaces an authoritative fresh-session guard conflict while this page still owns the UI', async () => {
    store.dispatch(sessionActions.setCurrentSession('previous-session'))
    store.dispatch(chatActions.addMessage({ role: 'assistant', content: 'old conversation' }))
    const guardError = Object.assign(new Error('active task changed while creating a fresh task'), {
      status: 409,
      code: 'fresh_session_guard_failed',
      body: {
        code: 'fresh_session_guard_failed',
        reason: 'session_changed',
      },
    })
    vi.spyOn(api, 'newSession').mockRejectedValue(guardError)

    await expect(store.dispatch(startFreshChat({
      expectedSessionId: 'previous-session',
    })).unwrap()).rejects.toThrow('active task changed while creating a fresh task')

    expect(store.getState().session.currentSessionId).toBe('')
    expect(store.getState().chat.timeline).toEqual([])
  })

  it('provisions a fresh task in the requested durable workspace', async () => {
    const create = vi.spyOn(api, 'newSession').mockResolvedValue({
      status: 'ok',
      session_id: 'fresh-in-recent-project',
      project: '/recent/project',
      workspace_kind: 'project',
    })

    await store.dispatch(startFreshChat({
      projectPath: '/recent/project',
      workspaceKind: 'project',
    })).unwrap()

    expect(create).toHaveBeenCalledWith(undefined, undefined, 'project', '/recent/project')
    expect(store.getState().session).toMatchObject({
      currentSessionId: 'fresh-in-recent-project',
      projectPath: '/recent/project',
      workspaceKind: 'project',
    })
  })

  it('does not let a stale Desktop reopen replace a newer or newly running task', async () => {
    const create = vi.spyOn(api, 'newSession')
    store.dispatch(sessionActions.setCurrentSession('newer-session'))

    await store.dispatch(startFreshChat({
      expectedSessionId: 'stale-session',
      requireIdle: true,
    })).unwrap()
    expect(create).not.toHaveBeenCalled()

    store.dispatch(chatActions.setRunning(true))
    await store.dispatch(startFreshChat({
      expectedSessionId: 'newer-session',
      requireIdle: true,
    })).unwrap()
    expect(create).not.toHaveBeenCalled()
    expect(store.getState().session.currentSessionId).toBe('newer-session')
  })

  it('rechecks Desktop reopen safety after the async conversation-cancel barrier', async () => {
    const create = vi.spyOn(api, 'newSession')
    store.dispatch(sessionActions.setCurrentSession('reopen-session'))
    store.dispatch(chatActions.setRunning(false))

    const reopening = store.dispatch(startFreshChat({
      expectedSessionId: 'reopen-session',
      requireIdle: true,
    }))
    // Lands after the thunk's initial guard/cancel dispatch but before its
    // awaited continuation. The post-cancel guard must observe it.
    store.dispatch(chatActions.setRunning(true))
    await reopening.unwrap()

    expect(create).not.toHaveBeenCalled()
    expect(store.getState().session.currentSessionId).toBe('reopen-session')
    expect(store.getState().chat.isRunning).toBe(true)
  })

  it('does not apply a guarded fresh response after navigation or a run starts', async () => {
    store.dispatch(sessionActions.setCurrentSession('reopen-session'))
    store.dispatch(sessionActions.setProjectPath('/reopen-project'))
    store.dispatch(chatActions.setRunning(false))
    const first = deferred<Awaited<ReturnType<typeof api.newSession>>>()
    const create = vi.spyOn(api, 'newSession').mockReturnValueOnce(first.promise)

    const reopening = store.dispatch(startFreshChat({
      expectedSessionId: 'reopen-session',
      requireIdle: true,
    }))
    await vi.waitFor(() => expect(create).toHaveBeenCalled())
    store.dispatch(sessionActions.setCurrentSession('navigated-session'))
    store.dispatch(chatActions.clearChat())
    store.dispatch(chatActions.addMessage({ role: 'assistant', content: 'newer conversation' }))
    first.resolve({ status: 'ok', session_id: 'stale-fresh-session' })
    await reopening.unwrap()

    expect(store.getState().session.currentSessionId).toBe('navigated-session')
    expect(store.getState().chat.timeline).toHaveLength(1)
    expect(store.getState().chat.timeline[0]).toMatchObject({
      kind: 'message', data: { content: 'newer conversation' },
    })
    expect(create).toHaveBeenCalledWith(
      undefined,
      undefined,
      'project',
      '/reopen-project',
      { expectedSessionId: 'reopen-session', requireIdle: true },
    )

    store.dispatch(sessionActions.setCurrentSession('running-session'))
    store.dispatch(chatActions.clearChat())
    store.dispatch(chatActions.setRunning(false))
    const second = deferred<Awaited<ReturnType<typeof api.newSession>>>()
    create.mockReturnValueOnce(second.promise)
    const runningReopen = store.dispatch(startFreshChat({
      expectedSessionId: 'running-session',
      requireIdle: true,
    }))
    await vi.waitFor(() => expect(create).toHaveBeenCalledTimes(2))
    store.dispatch(chatActions.setRunning(true))
    second.resolve({ status: 'ok', session_id: 'stale-running-fresh' })
    await runningReopen.unwrap()

    expect(store.getState().session.currentSessionId).toBe('running-session')
    expect(store.getState().chat.isRunning).toBe(true)
  })

  it('ignores a failed guarded request after the user navigates away', async () => {
    store.dispatch(sessionActions.setCurrentSession('reopen-session'))
    const pending = deferred<Awaited<ReturnType<typeof api.newSession>>>()
    vi.spyOn(api, 'newSession').mockReturnValue(pending.promise)

    const reopening = store.dispatch(startFreshChat({
      expectedSessionId: 'reopen-session',
      requireIdle: true,
    }))
    await vi.waitFor(() => expect(api.newSession).toHaveBeenCalled())
    store.dispatch(sessionActions.setCurrentSession('navigated-session'))
    pending.reject(new Error('obsolete reopen failed'))

    await expect(reopening.unwrap()).resolves.toBeUndefined()
    expect(store.getState().session.currentSessionId).toBe('navigated-session')
  })

  it('allocates a fresh scratch workspace for no-project new tasks', async () => {
    const scratchPath = '/Users/test/.jcode/workspace/2026-08-19-001'
    const create = vi.spyOn(api, 'newSession').mockResolvedValue({
      status: 'ok',
      session_id: 'scratch-session',
      pwd: scratchPath,
      project: scratchPath,
      workspace_kind: 'scratch',
    })

    await store.dispatch(startScratchChat())

    expect(create).toHaveBeenCalledWith(undefined, undefined, 'scratch', undefined)
    expect(store.getState().session).toMatchObject({
      currentSessionId: 'scratch-session',
      projectPath: scratchPath,
      workspaceKind: 'scratch',
    })
  })

  it('preserves live text received after a gap snapshot was captured', async () => {
    store.dispatch(sessionActions.setCurrentSession('session-old'))
    const freshHistory = deferred<SessionEntry[]>()
    vi.spyOn(api, 'session').mockReturnValue(freshHistory.promise)
    const refresh = store.dispatch(loadSession({ uuid: 'session-old', background: true, recoverGap: true }))
    store.dispatch(chatActions.appendAgentText('live tail'))
    freshHistory.resolve(history('stale replay'))
    await refresh
    expect(JSON.stringify(store.getState().chat.timeline)).toContain('live tail')
    expect(JSON.stringify(store.getState().chat.timeline)).not.toContain('stale replay')
  })

  it('guards a background history repair from overwriting a newer navigation', async () => {
    store.dispatch(sessionActions.setCurrentSession('session-old'))
    store.dispatch(chatActions.addMessage({ role: 'user', content: 'keep me' }))
    const freshHistory = deferred<SessionEntry[]>()
    vi.spyOn(api, 'session').mockReturnValue(freshHistory.promise)
    const legacyResume = vi.spyOn(api, 'newSession')

    const refresh = store.dispatch(loadSession({ uuid: 'session-old', background: true }))
    await vi.waitFor(() => expect(api.session).toHaveBeenCalledWith('session-old'))
    store.dispatch(conversationLoadActions.begin({
      requestId: 'new-navigation',
      target: { uuid: 'session-new', project: '/new' },
    }))
    freshHistory.resolve(history('late stale replay'))
    await refresh

    expect(legacyResume).not.toHaveBeenCalled()
    expect(store.getState().chat.timeline[0]).toMatchObject({ data: { content: 'keep me' } })
  })

  it('flushes target WS events received after the history barrier in order', async () => {
    mockFollowUpAPIs()
    const prepared = deferred<SessionActivationResponse>()
    vi.spyOn(api, 'session').mockResolvedValue(history('snapshot'))
    vi.spyOn(api, 'activateSession').mockImplementation((request) => request.focus
      ? Promise.resolve(activation('session-live', '/live', true))
      : prepared.promise)

    const opening = store.dispatch(openConversation({ uuid: 'session-live', project: '/live' }))
    await vi.waitFor(() => expect(store.getState().conversationLoad.historyStatus).toBe('ready'))
    const handlers = createWSHandlers(() => store.getState(), store.dispatch)
    expect(handlers.pendingTaskId?.()).toBe('session-live')
    handlers.onPendingTaskEvent?.({
      type: 'agent_text', taskId: 'session-live', data: { text: 'live delta' },
    })
    prepared.resolve(activation('session-live', '/live', false))
    await opening

    expect(store.getState().chat.timeline).toEqual(expect.arrayContaining([
      expect.objectContaining({ kind: 'message', data: expect.objectContaining({ content: 'snapshot' }) }),
      expect.objectContaining({ kind: 'message', data: expect.objectContaining({ content: 'live delta' }) }),
    ]))
  })

  it('waits for the original task to become idle even when navigation is cancelled', async () => {
    mockFollowUpAPIs()
    const targetId = 'session-agent-done-cancel'
    const prepared = deferred<SessionActivationResponse>()
    vi.spyOn(api, 'session').mockResolvedValue(history('snapshot'))
    vi.spyOn(api, 'activateSession').mockReturnValue(prepared.promise)
    const chat = vi.spyOn(api, 'chat').mockResolvedValue({ status: 'ok', session_id: targetId })

    const opening = store.dispatch(openConversation({ uuid: targetId, project: '/pending' }))
    await vi.waitFor(() => expect(store.getState().conversationLoad.historyStatus).toBe('ready'))
    const wake = vi.spyOn(outbox, 'wake')
    const handlers = createWSHandlers(() => store.getState(), store.dispatch)
    handlers.onPendingTaskEvent?.({
      type: 'agent_done', taskId: targetId, data: { task_id: targetId },
    })

    expect(wake).not.toHaveBeenCalled()
    await store.dispatch(cancelConversationLoad())
    prepared.resolve(activation(targetId, '/pending', false))
    await opening
    handlers.onTaskStatus?.(targetId, false)
    expect(wake).toHaveBeenCalledExactlyOnceWith(targetId)
    expect(chat).not.toHaveBeenCalled()
  })

  it('does not drain a second queued turn when buffered agent_done commits', async () => {
    mockFollowUpAPIs()
    const targetId = 'session-agent-done-commit'
    const prepared = deferred<SessionActivationResponse>()
    vi.spyOn(api, 'session').mockResolvedValue(history('snapshot'))
    vi.spyOn(api, 'activateSession').mockImplementation((request) => request.focus
      ? Promise.resolve(activation(targetId, '/pending', true))
      : prepared.promise)
    const chat = vi.spyOn(api, 'chat').mockResolvedValue({ status: 'ok', session_id: targetId })

    const opening = store.dispatch(openConversation({ uuid: targetId, project: '/pending' }))
    await vi.waitFor(() => expect(store.getState().conversationLoad.historyStatus).toBe('ready'))
    const wake = vi.spyOn(outbox, 'wake')
    const handlers = createWSHandlers(() => store.getState(), store.dispatch)
    handlers.onPendingTaskEvent?.({
      type: 'agent_done', taskId: targetId, data: { task_id: targetId },
    })

    handlers.onTaskStatus?.(targetId, false)
    prepared.resolve(activation(targetId, '/pending', false))
    await opening
    expect(wake).toHaveBeenCalledExactlyOnceWith(targetId)
    expect(chat).not.toHaveBeenCalled()
  })
})
