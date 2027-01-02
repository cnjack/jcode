/**
 * App shell — orchestrates boot, WS, view routing.
 *
 * Boot flow (mirrors the Vue App.vue):
 *   1. initApiBase() already resolved in main.tsx (dual-host contract).
 *   2. GET /api/health → seed model/mode/workspace, gate on auth/setup.
 *   3. Load sidebar state and land on a fresh New Task (reusing bootstrap when possible).
 *   4. Render the active view (chat / automations / cloud-mobile) wrapped in the
 *      jcode-ui RuntimeProvider so Thread/Composer read from the RTK store.
 *
 * The WS bridge lives for one authenticated workspace session.
 */

import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import {
  ArrowLeftIcon,
  CheckCircleIcon,
  DocumentDuplicateIcon,
  ExclamationCircleIcon,
  PlayIcon,
  StopIcon,
} from '@heroicons/react/24/outline'
import {
  RuntimeProvider,
  ToolRegistryProvider,
  ApiBaseProvider,
  createDefaultToolRegistry,
} from 'jcode-ui'
import { resolveAccess } from './app/access'
import { WEB_TOKEN_KEY } from './lib/authToken'
import { WSClient } from './lib/ws'
import { api, clearSessionHistoryCache, isAPIError } from './lib/api'
import { apiBase } from './lib/apiBase'
import { normalizeMode, type TaskItem } from './lib/types'
import { useAppDispatch, useAppSelector } from './app/hooks'
import {
  modelActions,
  sessionActions,
  uiActions,
  chatActions,
  loadWorkspaceState,
  openConversation,
  replaySession,
  startNewChat,
  startFreshChat,
} from './app/store'
import { outbox } from './app/outbox'
import { loadSession, loadSessions, loadTasks } from './app/store'
import { bridgeWS } from './app/wsBridge'
import { useChatRuntime } from './app/runtime'
import { ConversationSwitchStatus } from './components/ConversationLoadingView'
import { selectPreviewingConversation, selectShowSessionChrome, selectSwitchingConversation } from './app/selectors'
import {
  coldDesktopFreshTarget,
  initializePageBootState,
  markPageBootComplete,
  shouldBlockAppShortcut,
  shouldStartFreshOnWindowReopen,
  shouldShowBootScreen,
  startupLanding,
  type FreshTaskTarget,
} from './app/startup'
import { triggerKindLabel, type AutomationRun } from './lib/automation'
import { WorkspaceNavigation } from './components/WorkspaceNavigation'
import { ChatView } from './components/ChatView'
import { AutomationsView } from './components/AutomationsView'
import { CloudMobileView } from './components/CloudMobileView'
import { CommandPalette } from './components/CommandPalette'
import { AuthGate } from './components/AuthGate'
import { SetupView } from './components/SetupView'
import { SettingsView } from './components/SettingsView'
import { GeneratedImageToolRenderer } from './components/GeneratedImageToolRenderer'
import { TopBar } from './components/TopBar'
import { CloudSyncToggle } from './components/CloudSyncToggle'
import { DesktopTitlebar } from './components/DesktopTitlebar'
import { ComputerShotPiP } from './components/ComputerShotPiP'
import { RightPanel } from './components/RightPanel'
import { SessionControlBar } from './components/SessionControlBar'
import { sessionControls } from './lib/sessionControl'
import { TerminalPanel } from './components/TerminalPanel'
import { RemoteConnectWizard } from './components/RemoteConnectWizard'
import { UpdateBanner } from './components/UpdateBanner'
import type { RemotePrefill } from './lib/remote'
import { isTauri } from './lib/useDesktop'
import { AppUpdateProvider } from './lib/useAppUpdate'

let pageHasBooted = initializePageBootState()

export default function App() {
  const dispatch = useAppDispatch()
  const activeView = useAppSelector((s) => s.ui.activeView)
  const startup = useAppSelector((s) => s.ui.startup)
  const authRequired = useAppSelector((s) => s.ui.authRequired)
  const bootPending = startup !== 'ready'
  const connectionError = useAppSelector((s) => s.ui.connectionError)
  // One-shot handoff from the form. Keep credentials out of Redux actions.
  const justVerified = useRef<string | undefined>(undefined)
  const wsRef = useRef<WSClient | null>(null)
  const disconnectWS = useCallback(() => {
    if (!wsRef.current) return
    wsRef.current.disconnect()
    wsRef.current = null
    dispatch(sessionActions.setWsConnected(false))
  }, [dispatch])
  const freshTaskRef = useRef<Promise<void> | null>(null)
  const [freshTaskPending, setFreshTaskPending] = useState(false)
  const openFreshTask = useCallback((target?: FreshTaskTarget) => {
    if (freshTaskRef.current) return freshTaskRef.current
    setFreshTaskPending(true)
    const pending = (async () => {
      try {
        await dispatch(startFreshChat(target)).unwrap()
      } finally {
        freshTaskRef.current = null
        setFreshTaskPending(false)
      }
    })()
    freshTaskRef.current = pending
    return pending
  }, [dispatch])

  // First open, successful login and completed setup share one boot path.
  // A 401 inside an allSettled workspace load supersedes this attempt
  // synchronously, even before the next React effect cleanup.
  useEffect(() => {
    if (startup !== 'checking') return
    let cancelled = false
    const current = () => !cancelled && store_getState().ui.startup === 'checking'
    async function boot() {
      try {
        const h = await api.health()
        if (!current()) return
        dispatch(uiActions.setAuthRequired(!!h.auth_required))
        const login = justVerified.current
        justVerified.current = undefined
        const access = await resolveAccess(h, current, login)
        if (!current() || !access) return
        if (access !== 'workspace') {
          dispatch(uiActions.setStartup(access))
          return
        }
        sessionControls.configure(h.session_control === 1, (...args) => api.control(...args))
        const previous = store_getState()
        const resumeId = pageHasBooted ? previous.session.currentSessionId : ''
        const returnView = previous.ui.activeView
        dispatch(modelActions.setProvider(h.provider))
        dispatch(modelActions.setModel(h.model))
        dispatch(modelActions.setAgent(h.agent || ''))
        dispatch(modelActions.setMode(normalizeMode(h.mode)))
        dispatch(modelActions.setServerVersion(h.version))
        dispatch(modelActions.setImageSupport(!!h.image_support))
        dispatch(sessionActions.setProjectPath(h.project || h.workspace_key || h.pwd))
        dispatch(sessionActions.setWorkspaceKind(h.workspace_kind))
        const activeProject = h.project || h.workspace_key || h.pwd
        // Another tab may have focused a different task during sign-in.
        const activeSessionId = resumeId || h.session_id || ''
        dispatch(sessionActions.setCurrentSession(activeSessionId))
        dispatch(chatActions.clearChat())
        // Subscribe after access is
        // verified, before loading pending approvals and history.
        const client = new WSClient({ activeTaskId: () => undefined })
        wsRef.current = client
        bridgeWS(client, store_getState, dispatch)
        await dispatch(loadWorkspaceState())
        if (!current()) return
        const state = store_getState()
        const indexedTask = activeSessionId
          ? state.session.tasks.find((task) => task.uuid === activeSessionId)
          : undefined
        const indexedSession = activeSessionId
          ? state.session.sessions.find((session) => session.uuid === activeSessionId)
          : undefined
        let landing = startupLanding(
          !pageHasBooted,
          activeSessionId,
          !!(indexedTask || indexedSession),
          !!h.running,
          resumeId && resumeId !== h.session_id ? undefined : h.fresh_session,
        )
        const freshTarget = coldDesktopFreshTarget(
          !pageHasBooted,
          isTauri,
          h.recent_project,
          h.recent_workspace_kind,
        )
        if (
          landing === 'reuse_bootstrap' &&
          freshTarget &&
          (freshTarget.workspaceKind === 'scratch' || freshTarget.projectPath !== activeProject)
        ) {
          landing = 'provision'
        }
        if (landing === 'restore') {
          await dispatch(openConversation({
            uuid: activeSessionId,
            project: indexedTask?.project || activeProject,
            title: indexedTask?.title || indexedSession?.title,
            workspaceKind: indexedTask?.workspace_kind,
          }))
        } else if (landing === 'reuse_bootstrap') {
          // A fresh bootstrap engine is already the correct New Task. Reuse
          // its UUID so the first task-scoped WS frames are not filtered, and
          // avoid allocating a second empty engine/last-session pointer.
          dispatch(sessionActions.setCurrentSession(activeSessionId))
          dispatch(chatActions.clearChat())
        } else {
          await openFreshTask({
            ...(freshTarget || {}),
            expectedSessionId: activeSessionId,
          })
        }
        if (!current()) return
        if (returnView !== 'chat') dispatch(uiActions.setView(returnView))
        pageHasBooted = true
        markPageBootComplete()
        dispatch(uiActions.setStartup('ready'))
      } catch (err) {
        if (current()) {
          disconnectWS()
          dispatch(uiActions.setConnectionError(err instanceof Error ? err.message : String(err)))
        }
      }
    }
    void boot()
    return () => {
      cancelled = true
    }
  }, [dispatch, disconnectWS, openFreshTask, startup])

  // Desktop close-to-tray keeps the WebView alive, so reopening does not rerun
  // boot. The native shell emits this event only on a hidden→visible transition.
  // Keep a running task in view (approval/stop controls must not disappear);
  // otherwise reopening intentionally lands on a fresh New Task.
  useEffect(() => {
    if (!isTauri || bootPending) return
    let disposed = false
    let unlisten: (() => void) | undefined
    void (async () => {
      try {
        const { listen } = await import('@tauri-apps/api/event')
        const stop = await listen('jcode://window-reopened', () => {
          void (async () => {
            const queriedSessionId = store_getState().session.currentSessionId
            try {
              const status = await api.status(queriedSessionId || undefined)
              const current = store_getState()
              if (disposed || current.ui.startup !== 'ready' || current.session.currentSessionId !== queriedSessionId) return
              const running = current.chat.isRunning || !!status.running
              if (!shouldStartFreshOnWindowReopen(running)) return
              await openFreshTask({ expectedSessionId: queriedSessionId, requireIdle: true })
            } catch (err) {
              const current = store_getState()
              if (disposed || current.ui.startup !== 'ready' || current.session.currentSessionId !== queriedSessionId) return
              if (isAPIError(err) && err.status === 404) {
                try {
                  await openFreshTask({ expectedSessionId: queriedSessionId, requireIdle: true })
                } catch (freshErr) {
                  dispatch(uiActions.setConnectionError(freshErr instanceof Error ? freshErr.message : String(freshErr)))
                }
                return
              }
              dispatch(uiActions.setConnectionError(err instanceof Error ? err.message : String(err)))
            }
          })()
        })
        if (disposed) stop()
        else unlisten = stop
      } catch (err) {
        if (!disposed) dispatch(uiActions.setConnectionError(err instanceof Error ? err.message : String(err)))
      }
    })()
    return () => {
      disposed = true
      unlisten?.()
    }
  }, [dispatch, openFreshTask, bootPending])

  useEffect(() => {
    if (!authRequired) return
    const changed = (event: StorageEvent) => {
      if (event.key !== WEB_TOKEN_KEY && event.key !== null) return
      outbox.stop()
      dispatch(uiActions.setStartup('auth'))
    }
    window.addEventListener('storage', changed)
    return () => window.removeEventListener('storage', changed)
  }, [authRequired, dispatch])

  useEffect(() => {
    if (bootPending) return
    outbox.onAccepted = (sid, item, content, live, key) => {
      // HTTP, WebSocket and journal replay share one opaque row identity.
      const state = store_getState()
      if (state.session.currentSessionId === sid) {
        if (live) {
          dispatch(chatActions.addMessage({ id: key, role: 'user', content, images: item.images, citation: item.citation }))
        } else if (!state.chat.timeline.some(m => m.kind === 'message' && m.data.id === key)) {
          // Both the echo and POST response may have been lost. Recover
          // ordering, uploaded paths and any reply from the actual journal.
          // A rewound receipt tombstone must not recreate deleted content.
          void dispatch(loadSession({ uuid: sid, background: true }))
        }
      }
      void dispatch(loadSessions())
      void dispatch(loadTasks())
    }
    const connect = () => {
      if (outbox.getSnapshot().scope) return outbox.reconnect()
      void outbox.start().catch(() => {
        // The editor retains input if persistence is unavailable.
      })
    }
    connect()
    window.addEventListener('online', connect)
    return () => {
      window.removeEventListener('online', connect)
      outbox.onAccepted = undefined
      outbox.stop()
    }
  }, [bootPending, dispatch])

  // Keep the subscribed socket through checking → ready. Any return to a
  // gate (including a late 401 while loading the workspace) drops it.
  useEffect(() => {
    if (startup !== 'ready' && startup !== 'checking') {
      disconnectWS()
      sessionControls.configure(false)
      clearSessionHistoryCache()
    }
  }, [startup, disconnectWS])
  useEffect(() => () => { disconnectWS(); sessionControls.configure(false); clearSessionHistoryCache() }, [disconnectWS])

  // Global keyboard shortcuts: ⌘K (command palette), ⌘N / ⇧⌘O (new chat), Esc
  // (close overlays). ⌘N is reserved by browsers (new window) so it only fires
  // in the desktop app; ⇧⌘O is interceptable everywhere and is the shortcut
  // shown in the UI.
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      const meta = e.metaKey || e.ctrlKey
      if (bootPending || freshTaskRef.current) {
        if (shouldBlockAppShortcut(true, meta, e.key, e.shiftKey)) e.preventDefault()
        return
      }
      if (meta && e.key === 'k' && !e.shiftKey) {
        e.preventDefault()
        dispatch(uiActions.setPaletteOpen(true))
      } else if (meta && !e.shiftKey && e.key === 'n') {
        e.preventDefault()
        void dispatch(startNewChat())
      } else if (meta && e.shiftKey && e.key.toLowerCase() === 'o') {
        e.preventDefault()
        void dispatch(startNewChat())
      } else if (meta && e.key === ',') {
        e.preventDefault()
        dispatch(uiActions.setView('settings'))
      } else if (e.key === 'Escape') {
        dispatch(uiActions.setPaletteOpen(false))
        if (activeView === 'settings') dispatch(uiActions.setView('chat'))
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [dispatch, activeView, bootPending])

  if (startup === 'auth' || startup === 'expired') {
    return (
      <AuthGate
        expired={startup === 'expired'}
        onVerified={(token) => {
          justVerified.current = token
          dispatch(uiActions.setStartup('checking'))
        }}
      />
    )
  }
  if (startup === 'setup') {
    return <SetupView />
  }
  if (connectionError) {
    return <ErrorScreen message={connectionError} />
  }
  if (shouldShowBootScreen(bootPending, freshTaskPending)) {
    return <BootScreen />
  }

  // The update provider wraps the whole shell so both the UpdateBanner and the
  // Settings "version & updates" row share one auto-update state machine.
  return (
    <AppUpdateProvider>
      <Shell activeView={activeView} />
    </AppUpdateProvider>
  )
}

// store_getState is bound lazily to avoid a circular import at module eval.
// It reads from the singleton store exported by app/store.
import { store } from './app/store'
function store_getState() {
  return store.getState()
}

type PanelType = 'terminal' | 'files' | 'changes' | 'plan' | 'artifacts'

function Shell({ activeView }: { activeView: 'chat' | 'automations' | 'cloud-mobile' | 'automation-run' | 'settings' }) {
  const dispatch = useAppDispatch()
  const runtime = useChatRuntime()
  const registry = useRef(createDefaultToolRegistry().register('generate_image', GeneratedImageToolRenderer)).current
  const sessionId = useAppSelector(s => s.session.currentSessionId)
  const paletteOpen = useAppSelector((s) => s.ui.paletteOpen)
  const isRunning = useAppSelector((s) => s.chat.isRunning)
  const wsConnected = useAppSelector((s) => s.session.wsConnected)
  const showSessionChrome = useAppSelector(selectShowSessionChrome)
  const previewingConversation = useAppSelector(selectPreviewingConversation)
  const switching = useAppSelector(selectSwitchingConversation)
  // React 18 forwards inert as a string attribute. Leave navigation available
  // for a newer selection while preventing actions against the old task.
  const freeze = switching ? { inert: '' } : undefined

  // Panel state — a right panel (files/changes/plan/artifacts) and a
  // bottom panel (terminal) that can be open simultaneously.
  const [rightPanelOpen, setRightPanelOpen] = useState(false)
  const [rightPanelTab, setRightPanelTab] = useState<'files' | 'changes' | 'plan' | 'artifacts'>('files')
  const [selectedArtifactID, setSelectedArtifactID] = useState('')
  const [bottomPanel, setBottomPanel] = useState<'none' | 'terminal'>('none')
  const [bottomPanelHeight, setBottomPanelHeight] = useState(260)
  const [activeRun, setActiveRun] = useState<AutomationRun | null>(null)
  const [remoteWizardOpen, setRemoteWizardOpen] = useState(false)
  const [remotePrefill, setRemotePrefill] = useState<RemotePrefill | null>(null)

  const openRun = useCallback((run: AutomationRun) => {
    setActiveRun(run)
    dispatch(uiActions.setView('automation-run'))
    void dispatch(replaySession(run.session_id))
  }, [dispatch])

  const openAutomationConversation = useCallback((conversation: TaskItem) => {
    void dispatch(openConversation({
      uuid: conversation.uuid,
      project: conversation.project,
      title: conversation.title,
      workspaceKind: conversation.workspace_kind,
    }))
  }, [dispatch])

  const closeRun = useCallback(() => {
    setActiveRun(null)
    dispatch(uiActions.setView('automations'))
  }, [dispatch])

  const togglePanel = useCallback((panel: PanelType) => {
    if (panel === 'terminal') {
      setBottomPanel((p) => (p === 'terminal' ? 'none' : 'terminal'))
      return
    }
    setRightPanelTab((current) => {
      if (rightPanelOpen && current === panel) {
        setRightPanelOpen(false)
        return current
      }
      setRightPanelOpen(true)
      return panel
    })
  }, [rightPanelOpen])

  // Panel keyboard shortcuts: ⇧⌘P (plan), ⇧⌘E (files), ⇧⌘G (changes),
  // ⇧⌘A (artifacts), ⌘` / ⌘J (terminal).
  useEffect(() => {
    function onKey(e: KeyboardEvent) {
      const meta = e.metaKey || e.ctrlKey
      if (meta && e.shiftKey && e.key.toLowerCase() === 'p') {
        e.preventDefault(); togglePanel('plan')
      } else if (meta && e.shiftKey && e.key.toLowerCase() === 'e') {
        e.preventDefault(); togglePanel('files')
      } else if (meta && e.shiftKey && e.key.toLowerCase() === 'g') {
        e.preventDefault(); togglePanel('changes')
      } else if (meta && e.shiftKey && e.key.toLowerCase() === 'a') {
        e.preventDefault(); togglePanel('artifacts')
      } else if (meta && !e.shiftKey && (e.key === '`' || e.key.toLowerCase() === 'j')) {
        // ⌘` never reaches the page on macOS (OS window cycling), so ⌘J is the
        // alias shown in the UI. `!e.shiftKey` keeps ⇧⌘J (DevTools) intact.
        e.preventDefault(); togglePanel('terminal')
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [togglePanel])

  useEffect(() => {
    function onArtifactUpserted(event: Event) {
      const detail = (event as CustomEvent<{ artifact_id?: string }>).detail
      setSelectedArtifactID(detail?.artifact_id || '')
      setRightPanelTab('artifacts')
      setRightPanelOpen(true)
    }
    window.addEventListener('jcode:artifact-upserted', onArtifactUpserted)
    return () => window.removeEventListener('jcode:artifact-upserted', onArtifactUpserted)
  }, [])

  useEffect(() => {
    function onOpenArtifact(event: Event) {
      const detail = (event as CustomEvent<{ artifact_id?: string }>).detail
      setSelectedArtifactID(detail?.artifact_id || '')
      setRightPanelTab('artifacts')
      setRightPanelOpen(true)
    }
    window.addEventListener('jcode:open-artifact', onOpenArtifact)
    return () => window.removeEventListener('jcode:open-artifact', onOpenArtifact)
  }, [])

  useEffect(() => {
    function onOpenRemote(e: Event) {
      const detail = (e as CustomEvent<RemotePrefill | null>).detail
      setRemotePrefill(detail ?? null)
      setRemoteWizardOpen(true)
    }
    window.addEventListener('jcode:open-remote-connect', onOpenRemote)
    return () => window.removeEventListener('jcode:open-remote-connect', onOpenRemote)
  }, [])

  // Bottom-panel resize handle.
  const startResize = useCallback((e: React.MouseEvent) => {
    e.preventDefault()
    const startY = e.clientY
    const startH = bottomPanelHeight
    function onMove(ev: MouseEvent) {
      const diff = startY - ev.clientY
      setBottomPanelHeight(Math.max(120, Math.min(600, startH + diff)))
    }
    function onUp() {
      document.removeEventListener('mousemove', onMove)
      document.removeEventListener('mouseup', onUp)
    }
    document.addEventListener('mousemove', onMove)
    document.addEventListener('mouseup', onUp)
  }, [bottomPanelHeight])

  return (
    <RuntimeProvider runtime={runtime}>
      {/* ApiBaseProvider lets tool renderers (browser/computer screenshots)
          resolve "/api/…" image refs against the real backend origin — required
          in the Tauri shell, where the page itself is served from tauri://localhost
          and a bare relative <img src> would 404. '' in browser mode (same-origin). */}
      <ApiBaseProvider apiBase={apiBase}>
        <ToolRegistryProvider registry={registry}>
        <div className="app-shell relative flex h-[100dvh] overflow-hidden bg-[var(--color-background)] text-[var(--color-foreground)]">
          {/* Native title-bar drag strip — hidden in browser, shown in Tauri (CSS). */}
          <div className="titlebar-drag" data-tauri-drag-region aria-hidden="true" />
          {/* Every native desktop exposes the same task context and application
              launchers. macOS places them in its overlay band; Windows/Linux
              place the row at the top of the web content below the OS chrome. */}
          <div className="contents" {...freeze}>
            {showSessionChrome && isTauri && (
              <DesktopTitlebar
                isRunning={isRunning}
                wsConnected={wsConnected}
                activePanel={rightPanelOpen ? rightPanelTab : 'none'}
                terminalOpen={bottomPanel === 'terminal'}
                onTogglePanel={togglePanel}
              />
            )}
            {showSessionChrome && !isTauri && (
              <TopBar
                isRunning={isRunning}
                wsConnected={wsConnected}
                activePanel={rightPanelOpen ? rightPanelTab : 'none'}
                terminalOpen={bottomPanel === 'terminal'}
                onTogglePanel={togglePanel}
              />
            )}
            {/* Browser fallback: retain the standalone per-session switch. */}
            {showSessionChrome && !isTauri && <CloudSyncToggle />}
            {/* Codex-style computer-use PiP — floats under the TopBar, shows the
                latest screenshot from the session's computer_screenshot calls. */}
            {activeView === 'chat' && <ComputerShotPiP />}
          </div>

          {/* Settings owns its own navigation rail and back action, so the
              conversation sidebar should only accompany workspace views. */}
          {activeView !== 'settings' && <WorkspaceNavigation />}

          {/* Main column: the chat/page surface is an inset rounded card with
              breathing room; its left corners are fully rounded because the
              sidebar is outside the card. */}
          {switching && <ConversationSwitchStatus />}
          <main className="workspace-main relative flex min-h-0 min-w-0 flex-1 flex-col" aria-busy={switching || undefined} {...freeze}>
            <SessionControlBar id={sessionId}
              visible={activeView === 'chat' && !previewingConversation} desktop={isTauri} />
            {activeView === 'chat' && <ChatView />}
            {activeView === 'automations' && (
              <AutomationsView onOpenRun={openRun} onOpenConversation={openAutomationConversation} />
            )}
            {activeView === 'cloud-mobile' && <CloudMobileView />}
            {activeView === 'automation-run' && (
              <AutomationRunReplay run={activeRun} onBack={closeRun} onOpenArtifacts={() => togglePanel('artifacts')} />
            )}
            {/* M18: settings is a first-class view, not an overlay dialog. */}
            {activeView === 'settings' && <SettingsView />}

            {/* Bottom panel (terminal) — lives under the inset surface. */}
            {bottomPanel === 'terminal' && (
              <div className="relative shrink-0 border-t border-[var(--color-border)]" style={{ height: bottomPanelHeight }}>
                <div
                  className="absolute -top-1 left-0 right-0 z-10 h-2 cursor-row-resize"
                  onMouseDown={startResize}
                >
                  <div className="absolute left-1/2 top-[3px] h-1 w-8 -translate-x-1/2 rounded-full bg-[var(--color-border)]" />
                </div>
                <TerminalPanel key={sessionId} task={sessionId} onClose={() => setBottomPanel('none')} />
              </div>
            )}
          </main>

          {/* Right panel (files/changes/plan/artifacts) — sibling of main. */}
          {rightPanelOpen && (
            <RightPanel
              activeTab={rightPanelTab}
              readOnly={activeView !== 'chat'}
              selectedArtifactID={selectedArtifactID}
              onClose={() => setRightPanelOpen(false)}
              onSwitchTab={setRightPanelTab}
            />
          )}

          {paletteOpen && <CommandPalette />}
          {/* Desktop auto-update toast — bottom-right, all views. */}
          <UpdateBanner />
          <RemoteConnectWizard
            open={remoteWizardOpen}
            prefill={remotePrefill}
            onClose={() => {
              setRemoteWizardOpen(false)
              setRemotePrefill(null)
            }}
            onBound={() => {
              setRemoteWizardOpen(false)
              setRemotePrefill(null)
              dispatch(uiActions.setView('chat'))
            }}
          />
        </div>
        </ToolRegistryProvider>
      </ApiBaseProvider>
    </RuntimeProvider>
  )
}

function AutomationRunReplay({ run, onBack, onOpenArtifacts }: { run: AutomationRun | null; onBack: () => void; onOpenArtifacts: () => void }) {
  const { t } = useTranslation()
  const isRunning = run ? (run.terminal_status || run.status) === 'running' || (!run.terminal_status && run.status === 'running') : false
  const status = run ? statusKind(run) : 'running'
  const StatusIcon = status === 'success' ? CheckCircleIcon : status === 'error' ? ExclamationCircleIcon : PlayIcon
  const statusLabel =
    status === 'success'
      ? t('automations.replay.completed')
      : status === 'error'
        ? t('automations.replay.failed')
        : t('automations.replay.running')

  async function stopRun() {
    if (!run) return
    await api.stop(run.session_id).catch(() => {})
  }

  return (
    <div className="page-surface flex min-h-0 flex-1 flex-col">
      <header className="flex shrink-0 flex-col gap-2 border-b border-[var(--color-border)] bg-[var(--color-surface)] px-4 py-3">
        <button
          type="button"
          onClick={onBack}
          className="inline-flex w-fit items-center gap-1.5 rounded-[var(--radius-md)] px-1.5 py-1 text-[12px] text-[var(--color-muted-foreground)] transition-colors hover:bg-[var(--color-muted)] hover:text-[var(--color-foreground)]"
        >
          <ArrowLeftIcon className="h-3.5 w-3.5" />
          {t('nav.automations')}
        </button>
        <div className="flex min-w-0 items-center gap-2">
          <h1 className="min-w-0 flex-1 truncate text-base font-semibold text-[var(--color-foreground)]">
            {run?.title || t('automations.runFallback')}
          </h1>
          <span className={`inline-flex shrink-0 items-center gap-1 rounded-full px-2 py-1 text-[11px] font-semibold ${statusClass(status)}`}>
            <StatusIcon className="h-3.5 w-3.5" />
            {statusLabel}
          </span>
          {!!run?.artifact_count && (
            <button type="button" onClick={onOpenArtifacts} className="inline-flex shrink-0 items-center gap-1 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-background)] px-2 py-1 text-[11px] text-[var(--color-foreground)] hover:bg-[var(--color-muted)]">
              <DocumentDuplicateIcon className="h-3.5 w-3.5" />
              {t('rightPanel.artifacts')} · {run.artifact_count}
              {run.artifact_unseen && <span className="h-1.5 w-1.5 rounded-full bg-[var(--color-accent-neutral)]" />}
            </button>
          )}
          {isRunning && (
            <button
              type="button"
              onClick={() => void stopRun()}
              className="inline-flex shrink-0 items-center gap-1 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-background)] px-2 py-1 text-[11px] text-[var(--color-foreground)] hover:bg-[var(--color-muted)]"
            >
              <StopIcon className="h-3.5 w-3.5" />
              {t('chat.stop')}
            </button>
          )}
        </div>
        {run && (
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[11.5px] text-[var(--color-muted-foreground)]">
            <span className="font-mono uppercase tracking-[0.05em]">{t('automations.replay.trigger')}</span>
            <span>{triggerKindLabel(run.trigger_kind, t)}</span>
            {run.project && (
              <>
                <span className="text-[var(--color-border)]">·</span>
                <span className="font-mono uppercase tracking-[0.05em]">{t('automations.replay.project')}</span>
                <span className="max-w-[360px] truncate">{run.project}</span>
              </>
            )}
            {run.start_time && (
              <>
                <span className="text-[var(--color-border)]">·</span>
                <span>{new Date(run.start_time).toLocaleString()}</span>
              </>
            )}
          </div>
        )}
        {run?.error_reason && status === 'error' && (
          <div className="rounded-[var(--radius-md)] border border-[var(--color-destructive)] bg-[var(--color-error-bg)] px-2.5 py-2 text-xs text-[var(--color-error-fg)]">
            {run.error_reason}
          </div>
        )}
      </header>
      <ChatView readOnly />
    </div>
  )
}

function statusKind(run: AutomationRun): 'success' | 'error' | 'running' {
  const s = run.terminal_status || run.status
  if (s === 'success') return 'success'
  if (s === 'error') return 'error'
  return 'running'
}

function statusClass(status: 'success' | 'error' | 'running'): string {
  if (status === 'success') return 'bg-[var(--color-success-bg)] text-[var(--color-success-fg)]'
  if (status === 'error') return 'bg-[var(--color-error-bg)] text-[var(--color-error-fg)]'
  return 'bg-[var(--accent-wash)] text-[var(--color-primary)]'
}

function ErrorScreen({ message }: { message: string }) {
  const { t } = useTranslation()
  return (
    <div className="flex h-screen flex-col items-center justify-center gap-2 bg-[var(--color-background)] text-[var(--color-foreground)]">
      <h1 className="text-xl font-semibold">{t('connection.errorTitle')}</h1>
      <p className="max-w-md text-center text-sm text-[var(--color-muted-foreground)]">{message}</p>
      <button
        type="button"
        onClick={() => location.reload()}
        className="mt-2 rounded-[var(--radius-md)] bg-[var(--color-primary)] px-3 py-1.5 text-sm text-[var(--color-on-primary)]"
      >
        {t('common.retry')}
      </button>
    </div>
  )
}

function BootScreen() {
  const { t } = useTranslation()
  return (
    <div
      className="flex h-screen items-center justify-center gap-2 bg-[var(--color-background)] text-sm text-[var(--color-muted-foreground)]"
      role="status"
      aria-live="polite"
      aria-busy="true"
    >
      <span
        className="h-4 w-4 animate-spin rounded-full border-2 border-[var(--color-border)] border-t-[var(--color-primary)]"
        aria-hidden="true"
      />
      <span>{t('common.loading')}</span>
    </div>
  )
}
