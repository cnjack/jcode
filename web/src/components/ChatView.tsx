/**
 * ChatView — the main chat column.
 *
 * Two states (matches Vue App.vue):
 *   - Welcome: no messages → centered hero ([ J CODE ]) + elevated composer.
 *   - Conversation: messages exist → feathered scrollable timeline + docked
 *     composer (no hard border-t; messages dissolve into the surface).
 *
 * The TopBar (floated top-right) carries the panel menu + connection status,
 * so there is NO separate header here.
 */

import { ModelProfilePanel } from './ModelProfilePanel'
import { ChatBubbleLeftRightIcon } from '@heroicons/react/24/outline'
import { AskUserCard, Thread, ThreadWelcome } from 'jcode-ui'
import { GoalBanner, ChatInput } from 'jcode-ui/product'
import { WorktreePanel } from './WorktreePanel'
import { useCallback, useMemo, useState, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'
import { selectPreviewingConversation } from '../app/selectors'
import { useAppSelector } from '../app/hooks'
import { useProductComposerHost } from '../app/composerHost'
import kimiBackground from '../assets/kimi-light-background.webp'
import zhipuBackground from '../assets/zhipu-light-background.webp'
import { sessionControls } from '../lib/sessionControl'
import { apiBase } from '../lib/apiBase'
import { saveFileLink, validateServiceFileLink } from '../lib/saveFileLink'
import { ConversationLoadingView } from './ConversationLoadingView'
import { TaskChecks } from './TaskChecks'
import { TaskWaits } from './AutomationWait'
import { TaskActivity } from './TaskActivity'
import { RemoteConnectionNotice } from './RemoteConnectionNotice'

const MODEL_BACKGROUNDS = {
  kimi: kimiBackground,
  zhipu: zhipuBackground,
} as const

type ModelBackdropKind = keyof typeof MODEL_BACKGROUNDS

export interface ChatViewProps {
  /** Read-only mode (automation-run replay): no composer, no follow. */
  readOnly?: boolean
}

/** Pending ("Thinking…") row — breathing ring + i18n label. The library's
 *  default is English-only; we override it here so the label follows the
 *  active locale (chat.thinking). Ring style lives in jcode-ui's CSS.
 *
 *  Rendered as `<PendingIndicator />` (NOT called as a render function) so
 *  its useTranslation hook stays on its own fiber — calling it directly as
 *  renderPending() would attach the hook to VirtualizedThread and trip the
 *  Rules of Hooks when the pending slot mounts/unmounts. */
function PendingIndicator() {
  const { t } = useTranslation()
  const label = t('chat.thinking')
  return (
    <div
      className="jcode-pending jcode-chat-col"
      role="status"
      aria-live="polite"
      aria-label={label}
    >
      <div className="jcode-pending__inner jcode-gutter">
        <span className="jcode-pending__ring" aria-hidden="true">
          <span className="jcode-pending-ring" />
        </span>
        <span className="jcode-pending__label">{label}</span>
      </div>
    </div>
  )
}

export function ChatView({ readOnly }: ChatViewProps) {
  const { t } = useTranslation()
  const taskId = useAppSelector((s) => s.session.currentSessionId)
  useSyncExternalStore(sessionControls.subscribe, sessionControls.version)
  const observing = !sessionControls.canWrite(taskId)
  const draftOnly = sessionControls.draftOnly(taskId) ? {
    notice: (
      <div role="status" data-control={sessionControls.view(taskId)?.state}
        className="flex min-w-0 flex-wrap items-center gap-x-2 text-xs text-[var(--color-muted-foreground)]">
        <span>{t('handoff.drafting')}</span>
        <button type="button" disabled={sessionControls.isBusy(taskId)}
          onClick={() => void sessionControls.refresh(taskId)}
          className="font-medium text-[var(--color-foreground)] underline underline-offset-2 disabled:opacity-50">
          {t('handoff.join')}
        </button>
      </div>
    ),
  } : undefined
  const onDownloadFile = useCallback((href: string, fileName: string): boolean => {
    const base = apiBase || document.baseURI
    try {
      if (new URL(href, base).origin !== new URL(base).origin) return false
    } catch {
      return false
    }

    void saveFileLink(href, fileName, taskId).catch((error: unknown) => {
      console.error('Failed to save linked file', error)
      window.alert(t('chat.fileDownloadFailed'))
    })
    return true
  }, [t, taskId])
  const validateDownloadFile = useCallback(
    (href: string, _fileName: string) => validateServiceFileLink(href, taskId),
    [taskId],
  )
  const turnDurationLabel = (durationMs: number) => {
    const totalSeconds = Math.max(0, Math.round(durationMs / 1000))
    const hours = Math.floor(totalSeconds / 3600)
    const minutes = Math.floor((totalSeconds % 3600) / 60)
    const seconds = totalSeconds % 60
    const duration = hours > 0
      ? t('chat.durationHours', { h: hours, m: minutes, s: seconds })
      : minutes > 0
        ? t('chat.durationMinutes', { m: minutes, s: seconds })
        : t('chat.durationSeconds', { n: seconds })
    return `${t('chat.turnDuration')} ${duration}`
  }
  const turnStrings = {
    turnDurationLabel,
    turnExpandLabel: t('chat.turnShowWork'),
    turnCollapseLabel: t('chat.turnHideWork'),
  }
  const workspaceKind = useAppSelector((s) => s.session.workspaceKind)
  const composer = useProductComposerHost()
  const attachmentDraft = useMemo(() => ({}), [taskId, composer.delivery?.scope])
  const [worktreeFor, setWorktreeFor] = useState('')
  const [profile, setProfile] = useState<{ task: string; select: (p: string, m: string) => Promise<void> }>()
  const modelPanel = profile && profile.task === taskId && !readOnly && !observing
    ? <ModelProfilePanel key={taskId} session={taskId} select={profile.select} close={() => setProfile(undefined)} />
    : null
  const host = useMemo(() => ({
    ...composer,
    modelProfile: taskId && !readOnly ? {
      label: t('modelProfile.title'),
      open: (select: (p: string, m: string) => Promise<void>) => setProfile({ task: taskId, select }),
    } : undefined,
    worktreePicker: taskId && workspaceKind !== 'scratch' && !readOnly
      ? { label: t('worktree.title'), open: () => setWorktreeFor(taskId) }
      : undefined,
  }), [composer, taskId, workspaceKind, readOnly, t])
  const worktrees = !observing && worktreeFor && worktreeFor === taskId
    ? <WorktreePanel key={`worktrees-${taskId}`} session={taskId} close={() => setWorktreeFor('')} /> : null
  const hasMessages = useAppSelector((s) => s.chat.timeline.length > 0)
  const sessionLoading = useAppSelector((s) => s.chat.sessionLoading)
  const previewing = useAppSelector(selectPreviewingConversation)
  const pendingAskUser = useAppSelector((s) => {
    for (const item of s.chat.timeline) {
      if (
        item.kind === 'tool' &&
        item.data.name === 'ask_user' &&
        !!item.data.askUserId &&
        item.data.status === 'running' &&
        !item.data.output
      ) {
        return item.data
      }
    }
    return null
  })
  const projectPath = useAppSelector((s) => s.session.projectPath)
  const backdropKind = useAppSelector((s) => {
    const provider = s.model.providers.find((candidate) => candidate.id === s.model.providerName)
    const model = provider?.models.find((candidate) => candidate.id === s.model.modelName)
    return modelBackdropKind([provider?.kind, s.model.providerName, provider?.name, s.model.modelName, model?.name])
  })
  const project = workspaceKind === 'scratch'
    ? t('workspace.noProject')
    : projectName(projectPath) || 'jcode'

  if (!readOnly && previewing) return <ConversationLoadingView />

  if (readOnly || (observing && !draftOnly)) {
    return (
      <div className="chat-panel flex min-h-0 flex-1 flex-col" data-observing={observing || undefined}>
        <div className="min-h-0 flex-1">
          <Thread
            threadKey={taskId}
            overscanBottom={8}
            emptyState={!readOnly && !sessionLoading && sessionControls.view(taskId) && (
              <ThreadWelcome
                logo={<ChatBubbleLeftRightIcon className="h-8 w-8 text-[var(--color-muted-foreground)]" />}
                title={t('handoff.readOnly')}
                subtitle={t('handoff.empty')}
              />
            )}
            renderPending={() => <PendingIndicator />}
            onDownloadFile={onDownloadFile}
            validateDownloadFile={validateDownloadFile}
            {...turnStrings}
          />
        </div>
        {observing && !readOnly && workspaceKind !== 'scratch' && (
          <TaskChecks key={'checks-' + taskId} session={taskId} readOnly />
        )}
      </div>
    )
  }

  // Resume in flight: swap to a skeleton the instant the click lands, so the
  // switch feels immediate instead of blank-until-ready (the old flow showed
  // nothing until the full history had fetched AND rebuilt).
  if (sessionLoading) {
    const label = t('chat.loadingConversation')
    return (
      <div className="chat-panel flex min-h-0 flex-1 flex-col">
        <div className="resume-skeleton jcode-chat-col" role="status" aria-live="polite" aria-label={label}>
          <div className="resume-skeleton__rows jcode-gutter">
            <div className="rs-row rs-row--user"><div className="rs-bar" style={{ width: '46%' }} /></div>
            <div className="rs-row"><div className="rs-bar" style={{ width: '78%' }} /></div>
            <div className="rs-row"><div className="rs-bar" style={{ width: '62%' }} /></div>
            <div className="rs-row rs-row--user"><div className="rs-bar" style={{ width: '38%' }} /></div>
            <div className="rs-row"><div className="rs-bar" style={{ width: '70%' }} /></div>
          </div>
          <span className="resume-skeleton__label">{label}</span>
        </div>
      </div>
    )
  }

  // Welcome screen: centered hero + elevated composer (no messages yet).
  if (!hasMessages) {
    const subtitle = t('welcome.subtitle')
    const title = workspaceKind === 'scratch'
      ? t('welcome.startWithoutProject')
      : t('welcome.startIn').replace('{project}', project)
    const [subtitleBefore, subtitleAfter] = subtitle.split('{kbd}')

    return (
      <div className="chat-panel welcome flex flex-1 flex-col items-center overflow-y-auto px-6">
        <ModelBackdrop kind={backdropKind} />
        <div className="welcome-aura" aria-hidden="true" />
        {/* Top half: hero floats above the centered composer. */}
        <div className="welcome-hero flex min-h-0 flex-1 flex-col items-center justify-end pb-10">
          <div className="welcome-logo select-none">
            <span className="wl-dim">[</span>
            <span className="wl-j">J</span>
            <span className="wl-fg">CODE</span>
            <span className="wl-dim">]</span>
          </div>
          <h2 className="welcome-title">{title}</h2>
          {!draftOnly && <p className="welcome-sub">
            {subtitleBefore}
            <kbd className="welcome-kbd">/</kbd>
            {subtitleAfter}
          </p>}
        </div>
        {/* Centered elevated composer. z-[2] keeps its upward-opening menus
            (model picker, slash palette) above the welcome hero text. */}
        <div className="welcome-composer z-[2] w-full max-w-4xl px-5">
          {!draftOnly && <RemoteConnectionNotice />}
          {worktrees}{modelPanel}
          <ChatInput host={host} attachmentDraft={attachmentDraft} draftOnly={draftOnly} elevated pickerPlacement="bottom" onSent={() => { /* timeline auto-follows */ }} />
        </div>
        {/* Bottom half balances the center */}
        <div className="min-h-0 flex-1" aria-hidden="true" />
      </div>
    )
  }

  // Active conversation: feathered timeline + docked composer (no border-t).
  // `.chat-col` is shared with messages so the input box width matches the
  // message column exactly (same max-width + 20px horizontal inset).
  return (
    <div className="chat-panel flex min-h-0 flex-1 flex-col" data-observing={observing || undefined}>
      <ModelBackdrop kind={backdropKind} />
      <div className="chat-content-layer min-h-0 flex-1">
        <Thread
          threadKey={taskId}
          overscanBottom={28}
          hidePendingAskUser
          renderPending={pendingAskUser ? () => null : () => <PendingIndicator />}
          onDownloadFile={onDownloadFile}
          validateDownloadFile={validateDownloadFile}
          {...turnStrings}
        />
      </div>
      {/* z-[2] keeps the composer’s upward-opening menus above the thread layer. */}
      <div className="chat-content-layer chat-col relative z-[2]">
        {!draftOnly && <>
          <RemoteConnectionNotice />
          {workspaceKind !== 'scratch' && <TaskChecks key={'checks-' + taskId} session={taskId} />}
          <TaskWaits key={`waits-${taskId}`} session={taskId} />
          {worktrees}{modelPanel}
          <TaskActivity key={taskId} session={taskId} />
          <GoalBanner host={host} />
        </>}
        <div className={pendingAskUser && !draftOnly ? 'hidden' : undefined} aria-hidden={pendingAskUser && !draftOnly ? true : undefined}>
          <ChatInput host={host} attachmentDraft={attachmentDraft} draftOnly={draftOnly} onSent={() => { /* timeline auto-follows via useStreamFollow */ }} />
        </div>
        {pendingAskUser && !draftOnly && (
          <AskUserCard
            key={pendingAskUser.askUserId}
            tool={pendingAskUser}
            placement="dock"
            strings={{
              title: t('askUser.needsAnswer'),
              helper: t('askUser.helper'),
              previous: t('askUser.previous'),
              next: t('askUser.next'),
              skip: t('askUser.skip'),
              submit: t('askUser.submit'),
              submitting: t('askUser.submitting'),
              customPlaceholder: t('askUser.customPlaceholder'),
              recommended: t('askUser.recommended'),
              multiSelect: t('askUser.multiSelect'),
              skipped: t('askUser.skipped'),
              noAnswer: t('askUser.noAnswer'),
              submitError: t('askUser.submitError'),
            }}
          />
        )}
      </div>
    </div>
  )
}

function ModelBackdrop({ kind }: { kind: ModelBackdropKind | null }) {
  return (
    <div
      className={`model-backdrop${kind ? ' is-visible' : ''}`}
      data-model-backdrop={kind ?? undefined}
      aria-hidden="true"
    >
      {kind && <img key={kind} className="model-backdrop-asset" src={MODEL_BACKGROUNDS[kind]} alt="" />}
    </div>
  )
}

function modelBackdropKind(values: Array<string | undefined>): ModelBackdropKind | null {
  const identity = values.filter(Boolean).join('|').toLowerCase()
  if (/kimi|moonshot/.test(identity)) return 'kimi'
  if (/zhipu|bigmodel|(^|[|/ _-])zai(?=$|[|/ _-])|(^|[|/ _-])glm(?=$|[|/ _-])/.test(identity)) {
    return 'zhipu'
  }
  return null
}

function projectName(path: string): string {
  if (!path) return ''
  if (path.startsWith('ssh://') || path.startsWith('docker://')) {
    const clean = path.replace(/^ssh:\/\//, '').replace(/^docker:\/\//, '')
    const parts = clean.split('/').filter(Boolean)
    return parts[parts.length - 1] || clean
  }
  const parts = path.split('/').filter(Boolean)
  return parts[parts.length - 1] || path
}
