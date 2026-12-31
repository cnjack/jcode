/**
 * Message — flat chat message (matches web/src/components/ChatMessage.vue).
 *
 * Layout:
 *   user      right-aligned muted bubble · actions below
 *   assistant left-aligned flat markdown · actions below
 *   system    compact semantic label + flat body
 *
 * Default user/assistant identity chrome is intentionally invisible: alignment
 * and surface communicate authorship while aria-label preserves semantics.
 * Custom header/avatar slots remain available to hosts that need explicit
 * identity. System and WeChat messages keep a compact visible source label.
 */

import { memo, useCallback, useEffect, useRef, useState } from 'react'
import type { MouseEvent, ReactNode } from 'react'
import {
  ArrowPathIcon,
  CheckIcon,
  HandThumbDownIcon,
  HandThumbUpIcon,
  PencilSquareIcon,
  Square2StackIcon,
} from '@heroicons/react/24/outline'
import type { Message as MessageData } from 'jcode-ui-core'
import { useRuntimeActions } from 'jcode-ui-core/runtime'
import { bindCodeBlockCopy } from '../lib/markdown.js'
import { useStreamingMarkdown } from '../lib/useStreamingMarkdown.js'
import { AttachmentList } from './Attachment.js'
import { BranchPicker } from './BranchPicker.js'
import { Reasoning } from './Reasoning.js'
import { Sources } from './Sources.js'

/** Render-prop overrides for the message chrome. Each replaces a piece of the
 *  default layout; omitting one keeps the built-in rendering unchanged. */
export interface MessageSlots {
  /** Supplies an avatar inside an opt-in role header. */
  avatar?: (message: MessageData) => ReactNode
  /** Replaces the entire role-header row (avatar + label). */
  header?: (message: MessageData) => ReactNode
  /** Appended to the tail of the action footer. */
  footerExtra?: (message: MessageData) => ReactNode
}

export interface MessageProps {
  message: MessageData
  /** Allow editing (typically user messages when idle). */
  canEdit?: boolean
  /** Handle links to downloadable files with a host-provided save flow. */
  onDownloadFile?: (href: string, fileName: string) => boolean
  /** Check that a file is available from the host before enabling its link. */
  validateDownloadFile?: (href: string, fileName: string) => Promise<boolean | null>
  /** Hide the legacy footer duration when a completed-turn disclosure owns it. */
  showDuration?: boolean
  /** Optional chrome overrides (avatar / header / footer tail). */
  slots?: MessageSlots
}

export const Message = memo(function Message({
  message,
  canEdit,
  onDownloadFile,
  validateDownloadFile,
  showDuration = true,
  slots,
}: MessageProps) {
  const actions = useRuntimeActions()
  const [copied, setCopied] = useState(false)
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(message.content)

  const isUser = message.role === 'user'
  const isSystem = message.role === 'system'
  const isAssistant = message.role === 'assistant'
  const isWechat = isUser && message.source === 'wechat'

  const systemColor =
    message.level === 'error'
      ? 'var(--jcode-color-destructive, var(--jcode-color-error-fg))'
      : message.level === 'notice'
        ? 'var(--jcode-color-muted-foreground)'
        : 'var(--jcode-color-warning-fg)'

  const labelColor = isSystem
    ? systemColor
    : isWechat
      ? 'var(--jcode-color-info-fg)'
      : 'var(--jcode-color-accent-neutral)'
  const roleLabel = isSystem
    ? message.level === 'error'
      ? 'Error'
      : 'System'
    : message.author
      ? message.author
      : isWechat
      ? 'WeChat'
      : isUser
        ? 'You'
        : 'JCODE'

  const durationLabel = formatDuration(message.durationMs)

  const copy = useCallback(async () => {
    try {
      await navigator.clipboard.writeText(message.content)
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    } catch {
      // clipboard unavailable
    }
  }, [message.content])

  const startEdit = useCallback(() => {
    setDraft(message.content)
    setEditing(true)
  }, [message.content])

  const saveEdit = useCallback(() => {
    const text = draft.trim()
    setEditing(false)
    if (text && text !== message.content) {
      actions.editMessage(message.id, text)
    }
  }, [actions, draft, message.content, message.id])

  const cancelEdit = useCallback(() => setEditing(false), [])

  const regenerate = useCallback(() => {
    actions.regenerate?.(message.id)
  }, [actions, message.id])

  const giveFeedback = useCallback(
    (rating: 'up' | 'down') => {
      // A recorded rating locks its own button; the opposite one re-rates.
      if (message.feedback === rating) return
      actions.submitFeedback?.(message.id, rating)
    },
    [actions, message.feedback, message.id],
  )

  const retry = useCallback(() => {
    actions.retryMessage?.(message.id)
  }, [actions, message.id])

  return (
    <div
      data-testid={`thread-message-${message.role}`}
      data-jcode-ui=""
      className="jcode-message jcode-chat-col group/msg jcode-animate-fade-in pt-3 pb-1.5"
      data-role={message.role}
      data-source={message.source}
      data-level={message.level}
      role="article"
      aria-label={slots?.header ? undefined : roleLabel}
    >
      {/* Regular user/assistant roles are communicated by layout. System and
          external-source messages keep a compact visible label. */}
      {slots?.header ? (
        slots.header(message)
      ) : (slots?.avatar || message.author || isSystem || isWechat) ? (
        <div className="jcode-message__header mb-2 flex items-center gap-2.5">
          {slots?.avatar?.(message)}
          <span className="text-[11px] font-semibold tracking-wide" style={{ color: labelColor }}>
            {roleLabel}
          </span>
        </div>
      ) : null}

      {/* Attachments — same Attachment tiles as composer (assistant-ui UserMessageAttachments). */}
      {message.images && message.images.length > 0 && (
        <div className="jcode-message__attachments jcode-gutter mb-2">
          <AttachmentList images={message.images} size={96} preview />
        </div>
      )}

      {message.reasoning && (
        <div className="jcode-message__reasoning jcode-gutter">
          <Reasoning reasoning={message.reasoning} durationMs={message.durationMs} />
        </div>
      )}

      {/* Body or inline edit — flat prose, no card bg/border. */}
      {editing ? (
        <div className="jcode-message__editor jcode-gutter">
          <textarea
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault()
                saveEdit()
              } else if (e.key === 'Escape') {
                e.preventDefault()
                cancelEdit()
              }
            }}
            className="min-h-20 max-h-80 w-full resize-y px-3 py-2.5 text-sm shadow-[var(--jcode-shadow-sm)] transition-[border-color,box-shadow] outline-none focus:border-[var(--jcode-color-primary)] focus:shadow-[0_0_0_3px_var(--jcode-accent-wash)]"
            style={{
              borderRadius: 'var(--jcode-radius-xl)',
              border: '1px solid var(--jcode-color-border)',
              background: 'var(--jcode-color-surface)',
              color: 'var(--jcode-color-foreground)',
              fontFamily: 'var(--jcode-font-sans)',
            }}
            // eslint-disable-next-line jsx-a11y/no-autofocus
            autoFocus
          />
          <div className="mt-2 flex items-center gap-2">
            <button type="button" onClick={saveEdit} className="jcode-btn jcode-btn-primary">
              Save
            </button>
            <button type="button" onClick={cancelEdit} className="jcode-btn jcode-btn-secondary">
              Cancel
            </button>
            <span className="text-[10px]" style={{ color: 'var(--jcode-color-muted-foreground)' }}>
              Enter to save · Esc to cancel
            </span>
          </div>
        </div>
      ) : (
        <MarkdownBody
          html={message.content}
          bubble={isUser}
          onDownloadFile={onDownloadFile}
          validateDownloadFile={validateDownloadFile}
        />
      )}

      {message.sources && message.sources.length > 0 && (
        <div className="jcode-message__sources jcode-gutter">
          <Sources sources={message.sources} onOpen={actions.openSource} />
        </div>
      )}

      {/* Action footer: branch stepper · duration · copy/edit/regenerate/feedback. */}
      {!editing && (
        <div className="jcode-message__footer jcode-gutter mt-0.5 flex items-center gap-2">
          <BranchPicker message={message} />
          {showDuration && durationLabel && isAssistant && (
            <span
              className="text-[10px] tabular-nums"
              style={{
                fontFamily: 'var(--jcode-font-mono)',
                color: 'var(--jcode-color-muted-foreground)',
                opacity: 0.7,
              }}
              title="Time this turn took"
            >
              {durationLabel}
            </span>
          )}
          <div
            className="jcode-msg-actions flex items-center gap-0.5"
            data-has-feedback={message.feedback ? 'true' : undefined}
          >
            <button
              type="button"
              onClick={copy}
              title={copied ? 'Copied' : 'Copy'}
              aria-label={copied ? 'Copied' : 'Copy'}
              className="jcode-msg-action-btn flex h-5 w-5 cursor-pointer items-center justify-center rounded-[var(--jcode-radius-md)]"
            >
              {copied ? (
                <CheckIcon className="h-3.5 w-3.5" style={{ color: 'var(--jcode-color-success)' }} />
              ) : (
                <Square2StackIcon className="h-3.5 w-3.5" />
              )}
            </button>
            {canEdit && !(actions.openSource && message.sources?.length) && (
              <button
                type="button"
                onClick={startEdit}
                title="Edit"
                aria-label="Edit"
                className="jcode-msg-action-btn flex h-5 w-5 cursor-pointer items-center justify-center rounded-[var(--jcode-radius-md)]"
              >
                <PencilSquareIcon className="h-3.5 w-3.5" />
              </button>
            )}
            {isAssistant && actions.regenerate && (
              <button
                type="button"
                onClick={regenerate}
                title="Regenerate"
                aria-label="Regenerate response"
                className="jcode-msg-action-btn flex h-5 w-5 cursor-pointer items-center justify-center rounded-[var(--jcode-radius-md)]"
              >
                <ArrowPathIcon className="h-3.5 w-3.5" />
              </button>
            )}
            {isAssistant && actions.submitFeedback && (
              <>
                <button
                  type="button"
                  onClick={() => giveFeedback('up')}
                  disabled={message.feedback === 'up'}
                  data-active={message.feedback === 'up' ? 'true' : undefined}
                  title="Good response"
                  aria-label="Good response"
                  aria-pressed={message.feedback === 'up'}
                  className="jcode-feedback-btn"
                >
                  <HandThumbUpIcon className="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  onClick={() => giveFeedback('down')}
                  disabled={message.feedback === 'down'}
                  data-active={message.feedback === 'down' ? 'true' : undefined}
                  title="Bad response"
                  aria-label="Bad response"
                  aria-pressed={message.feedback === 'down'}
                  className="jcode-feedback-btn"
                >
                  <HandThumbDownIcon className="h-3.5 w-3.5" />
                </button>
              </>
            )}
          </div>
          {slots?.footerExtra && slots.footerExtra(message)}
        </div>
      )}

      {/* System error detail */}
      {isSystem && message.level === 'error' && message.detail && (
        <details className="jcode-message__detail jcode-gutter mt-1">
          <summary className="cursor-pointer text-[11px] text-[var(--jcode-color-muted-foreground)]">
            details
          </summary>
          <pre
            className="mt-1 overflow-x-auto whitespace-pre-wrap px-2 py-1.5 font-mono text-[11px]"
            style={{
              color: 'var(--jcode-color-muted-foreground)',
              background: 'var(--jcode-color-muted)',
              borderRadius: 'var(--jcode-radius-md)',
            }}
          >
            {message.detail}
          </pre>
        </details>
      )}

      {/* Failed-turn retry — only when the host wired retryMessage. */}
      {isSystem && message.level === 'error' && actions.retryMessage && (
        <div className="jcode-gutter jcode-retry-row">
          <button
            type="button"
            onClick={retry}
            className="jcode-btn jcode-btn-secondary jcode-retry-btn"
          >
            <ArrowPathIcon className="h-3.5 w-3.5" />
            Retry
          </button>
        </div>
      )}
    </div>
  )
})

const MarkdownBody = memo(function MarkdownBody({
  html,
  bubble,
  onDownloadFile,
  validateDownloadFile,
}: {
  html: string
  bubble?: boolean
  onDownloadFile?: MessageProps['onDownloadFile']
  validateDownloadFile?: MessageProps['validateDownloadFile']
}) {
  // Streaming-stable rendering: unclosed fences/emphasis are completed before
  // parse, and finished top-level blocks are cached so long threads don't
  // re-render whole documents per token.
  const sanitized = useStreamingMarkdown(html)
  const unbindRef = useRef<(() => void) | null>(null)
  const rootRef = useRef<HTMLDivElement | null>(null)
  const verificationRef = useRef(new Map<string, Promise<boolean | null>>())
  const availabilityRef = useRef(new Map<string, 'checking' | 'available' | 'unavailable' | 'external'>())
  const bind = useCallback((el: HTMLDivElement | null) => {
    rootRef.current = el
    unbindRef.current?.()
    unbindRef.current = el ? bindCodeBlockCopy(el) : null
  }, [])
  useEffect(() => {
    const root = rootRef.current
    if (!root || !onDownloadFile || !validateDownloadFile) return
    let active = true

    for (const link of root.querySelectorAll<HTMLAnchorElement>('a')) {
      const fileName = downloadFileName(link)
      if (!fileName) continue
      const href = link.dataset.jcodeOriginalHref ?? link.getAttribute('href') ?? link.href
      link.dataset.jcodeOriginalHref = href

      let verification = verificationRef.current.get(href)
      if (!verification) {
        availabilityRef.current.set(href, 'checking')
        setDownloadLinkState(link, 'checking')
        verification = Promise.resolve().then(() => validateDownloadFile(href, fileName))
        verificationRef.current.set(href, verification)
      } else {
        setDownloadLinkState(link, availabilityRef.current.get(href) ?? 'checking')
      }

      void verification.then((available) => {
        const state = available === null ? 'external' : available ? 'available' : 'unavailable'
        availabilityRef.current.set(href, state)
        if (active && link.isConnected) setDownloadLinkState(link, state)
      }).catch(() => {
        availabilityRef.current.set(href, 'unavailable')
        if (active && link.isConnected) setDownloadLinkState(link, 'unavailable')
      })
    }

    return () => { active = false }
  }, [onDownloadFile, sanitized, validateDownloadFile])
  const handleClick = useCallback((event: MouseEvent<HTMLDivElement>) => {
    if (!onDownloadFile) return
    const target = event.target instanceof Element ? event.target.closest('a') : null
    if (!target || !event.currentTarget.contains(target)) return

    const fileName = downloadFileName(target)
    if (!fileName) return
    const href = target.dataset.jcodeOriginalHref ?? target.getAttribute('href') ?? target.href
    const state = availabilityRef.current.get(href)
    if (validateDownloadFile && state !== 'available' && state !== 'external') {
      event.preventDefault()
      return
    }
    if (state === 'external') return

    if (onDownloadFile(href, fileName)) {
      event.preventDefault()
    }
  }, [onDownloadFile, validateDownloadFile])
  return (
    <div
      ref={bind}
      onClick={handleClick}
      className={`jcode-message__body jcode-prose jcode-selectable jcode-gutter max-w-none break-words${bubble ? ' jcode-message-bubble' : ''}`}
      dangerouslySetInnerHTML={{ __html: sanitized }}
    />
  )
})

function setDownloadLinkState(link: HTMLAnchorElement, state: 'checking' | 'available' | 'unavailable' | 'external'): void {
  link.dataset.jcodeDownloadState = state
  if (state === 'available' || state === 'external') {
    const href = link.dataset.jcodeOriginalHref
    if (href) link.setAttribute('href', href)
    link.removeAttribute('aria-disabled')
    link.removeAttribute('tabindex')
    return
  }
  link.removeAttribute('href')
  link.setAttribute('aria-disabled', 'true')
  link.tabIndex = -1
}

function downloadFileName(link: HTMLAnchorElement): string | null {
  const declaredName = link.getAttribute('download')?.trim()
  if (declaredName) return declaredName

  const visibleName = link.textContent?.trim().replace(/[。.,!?;:)\]）】]+$/u, '')
  if (visibleName && /\.[a-z\d]{1,12}$/i.test(visibleName)) return visibleName.split(/[\\/]/).pop() ?? visibleName

  try {
    const pathName = decodeURIComponent(new URL(link.dataset.jcodeOriginalHref ?? link.href, document.baseURI).pathname)
    const pathBaseName = pathName.split('/').pop() ?? ''
    return /\.[a-z\d]{1,12}$/i.test(pathBaseName) ? pathBaseName : null
  } catch {
    return null
  }
}

function formatDuration(ms?: number): string {
  if (!ms || ms < 0) return ''
  const totalSec = Math.round(ms / 1000)
  if (totalSec < 60) return `${totalSec}s`
  const m = Math.floor(totalSec / 60)
  const s = totalSec % 60
  return s ? `${m}m ${s}s` : `${m}m`
}
