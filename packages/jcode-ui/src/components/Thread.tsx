/**
 * Thread — styled conversation container (wraps the headless Thread primitive).
 *
 * Wires up the per-kind renderers (Message / ToolCallCard / ApprovalBanner /
 * ActivityGroupCard / TurnChangesCard), coalescing ALL adjacent tools into
 * activity groups via mapItems (groupActivityTimeline). The legacy
 * exploring/batch branches remain for external hosts that feed those kinds
 * directly — Thread itself no longer produces them.
 */

import { useCallback, type ReactNode } from 'react'
import { Thread as ThreadPrimitive } from 'jcode-ui-core/primitives'
import { useRuntimeState } from 'jcode-ui-core/runtime'
import {
  isMessageItem,
  isToolItem,
  isApprovalItem,
  isActivityItem,
  isTurnItem,
  isExploringItem,
  isBatchItem,
  isTurnChangesItem,
  groupActivityTimeline,
  bindApprovalsToTools,
  groupCompletedTurns,
  appendTurnChangeSummaries,
  isStandaloneTool,
  getApprovalOutcome,
} from 'jcode-ui-core'
import { toolCallToRendererProps } from 'jcode-ui-core/adapters'
import type { ThreadItem, ToolCall } from 'jcode-ui-core'
import { Message } from './Message.js'
import { ToolCallCard } from './ToolCallCard.js'
import { ApprovalBanner } from './ApprovalBanner.js'
import { ActivityGroupCard } from './ActivityGroupCard.js'
import { ExploringGroupCard } from './ExploringGroupCard.js'
import { ToolBatchGroupCard } from './ToolBatchGroup.js'
import { TurnChangesCard } from './TurnChangesCard.js'
import { CompletedTurnCard } from './CompletedTurnCard.js'
import { useToolRegistry } from './ToolRegistryContext.js'

export interface ThreadProps {
  /** Change to reset virtual row measurements and follow the new conversation. */
  threadKey?: string
  /** Handle links to downloadable files with a host-provided save flow. */
  onDownloadFile?: (href: string, fileName: string) => boolean
  /** Check that a file is available from the host before enabling its link. */
  validateDownloadFile?: (href: string, fileName: string) => Promise<boolean | null>
  /** Disable virtualization (short/replay timelines). Default true. */
  virtualize?: boolean
  /** Empty-state node (typically `<ThreadWelcome>`). */
  emptyState?: ReactNode
  /** Follow-up content under the last turn when idle (typically
   *  `<Suggestions scroll>`), aligned to the chat column. */
  suggestions?: ReactNode
  /** Override the pending ("Thinking…") indicator. */
  renderPending?: () => ReactNode
  /** Label for the default pending indicator ("Thinking"). Ignored when
   *  renderPending is set. The library has no i18n; hosts pass a translated
   *  string here. */
  pendingLabel?: string
  /** className passthrough for the scroll container. */
  className?: string
  /** Extra bottom padding (px) to clear a sticky composer. */
  overscanBottom?: number
  /** Hide pending ask_user tools before activity grouping when a host presents
   *  them in a dedicated interaction dock. Resolved receipts remain visible. */
  hidePendingAskUser?: boolean
  /** Host-localized completed-turn duration label. */
  turnDurationLabel?: (durationMs: number) => string
  /** Accessible label for expanding/collapsing completed-turn work. */
  turnExpandLabel?: string
  turnCollapseLabel?: string
}

export function Thread({
  threadKey,
  onDownloadFile,
  validateDownloadFile,
  virtualize,
  emptyState,
  suggestions,
  renderPending,
  pendingLabel,
  className,
  overscanBottom,
  hidePendingAskUser = false,
  turnDurationLabel,
  turnExpandLabel,
  turnCollapseLabel,
}: ThreadProps): ReactNode {
  const { isRunning } = useRuntimeState()
  // Activity coalescing (batches absorbed, ALL adjacent tools grouped), then
  // per-turn "Changed N files" summaries (the last turn stays summary-free
  // while the agent is working).
  const mapItems = useCallback(
    (items: ThreadItem[]) => {
      const visibleItems = hidePendingAskUser
        ? items.filter((item) => !(
            item.kind === 'tool' &&
            item.data.name === 'ask_user' &&
            item.data.status === 'running' &&
            !item.data.output
          ))
        : items
      const approvalsBound = bindApprovalsToTools(visibleItems)
      const activityGrouped = groupActivityTimeline(approvalsBound)
      const withChanges = appendTurnChangeSummaries(activityGrouped, { isRunning })
      return groupCompletedTurns(withChanges, { isRunning })
    },
    [hidePendingAskUser, isRunning],
  )

  return (
    <ThreadPrimitive
      threadKey={threadKey}
      virtualize={virtualize}
      className={`jcode-thread messages-feather min-h-0 w-full flex-1 ${className ?? ''}`}
      overscanBottom={overscanBottom ?? 24}
      mapItems={mapItems}
      renderItem={(item) => renderItem(item, isRunning, {
        durationLabel: turnDurationLabel,
        expandLabel: turnExpandLabel,
        collapseLabel: turnCollapseLabel,
        onDownloadFile,
        validateDownloadFile,
      })}
      renderPending={renderPending ?? (() => <DefaultPending label={pendingLabel} />)}
      renderEmpty={emptyState ? () => emptyState : undefined}
      renderFooter={
        suggestions
          ? () => (
              <div className="jcode-thread-followups jcode-chat-col">
                <div className="jcode-gutter">{suggestions}</div>
              </div>
            )
          : undefined
      }
    />
  )
}

interface TurnRenderStrings {
  durationLabel?: (durationMs: number) => string
  expandLabel?: string
  collapseLabel?: string
  onDownloadFile?: (href: string, fileName: string) => boolean
  validateDownloadFile?: (href: string, fileName: string) => Promise<boolean | null>
}

function renderItem(item: ThreadItem, isRunning: boolean, turnStrings: TurnRenderStrings): ReactNode {
  if (isMessageItem(item)) {
    return (
      <Message
        message={item.data}
        canEdit={item.data.role === 'user' && !isRunning}
        onDownloadFile={turnStrings.onDownloadFile}
        validateDownloadFile={turnStrings.validateDownloadFile}
      />
    )
  }
  if (isActivityItem(item)) {
    return (
      <div className="jcode-chat-col">
        <ActivityGroupCard group={item.data} className="jcode-gutter" />
      </div>
    )
  }
  if (isTurnItem(item)) {
    return (
      <CompletedTurnCard
        turn={item.data}
        renderActivity={(activityItem) => renderItem(activityItem, false, turnStrings)}
        durationLabel={turnStrings.durationLabel}
        expandLabel={turnStrings.expandLabel}
        collapseLabel={turnStrings.collapseLabel}
        onDownloadFile={turnStrings.onDownloadFile}
        validateDownloadFile={turnStrings.validateDownloadFile}
      />
    )
  }
  // Legacy kinds — Thread no longer produces them; kept for hosts that do.
  if (isExploringItem(item)) {
    return (
      <div className="jcode-chat-col">
        <ExploringGroupCard group={item.data} className="jcode-gutter" />
      </div>
    )
  }
  if (isBatchItem(item)) {
    return (
      <div className="jcode-chat-col">
        <ToolBatchGroupCard group={item.data} className="jcode-gutter" />
      </div>
    )
  }
  if (isTurnChangesItem(item)) {
    return (
      <div className="jcode-chat-col">
        <TurnChangesCard summary={item.data} className="jcode-gutter" />
      </div>
    )
  }
  if (isToolItem(item)) {
    return (
      <div className="jcode-chat-col">
        {isStandaloneTool(item.data) ? (
          <StandaloneToolCall tool={item.data} />
        ) : (
          <ToolCallCard tool={item.data} className="jcode-gutter" />
        )}
      </div>
    )
  }
  if (isApprovalItem(item)) {
    return (
      <div className="jcode-chat-col">
        <div className="jcode-gutter jcode-approval-slot">
          <ApprovalBanner approval={item.data} />
        </div>
      </div>
    )
  }
  return null
}

function StandaloneToolCall({ tool }: { tool: ToolCall }): ReactNode {
  const registry = useToolRegistry()
  const approval = tool.approval
  const approvalOutcome = approval ? getApprovalOutcome(approval) : undefined
  if (approval && approvalOutcome === 'pending') {
    return (
      <div className="jcode-gutter jcode-standalone-approval" data-testid="tool-approval">
        <ApprovalBanner approval={approval} />
      </div>
    )
  }
  const effectiveTool = approvalOutcome === 'denied' && !tool.denied
    ? { ...tool, denied: true }
    : tool
  if (effectiveTool.denied) {
    return (
      <div className="jcode-gutter jcode-standalone-tool">
        <ToolCallCard tool={effectiveTool} />
      </div>
    )
  }
  const Renderer = registry.has(effectiveTool.name) ? registry.get(effectiveTool.name) : null
  if (!Renderer) {
    return (
      <div className="jcode-gutter jcode-standalone-tool" data-tool-name={effectiveTool.name}>
        <ToolCallCard tool={effectiveTool} />
      </div>
    )
  }
  return (
    <div className="jcode-gutter jcode-standalone-tool" data-tool-name={effectiveTool.name}>
      <Renderer {...toolCallToRendererProps(effectiveTool)} />
    </div>
  )
}

function DefaultPending({ label }: { label?: string }): ReactNode {
  const text = label ?? 'Thinking'
  return (
    <div
      className="jcode-pending jcode-chat-col"
      role="status"
      aria-live="polite"
      aria-label={text}
    >
      <div className="jcode-pending__inner jcode-gutter">
        <span className="jcode-pending__ring" aria-hidden="true">
          <span className="jcode-pending-ring" />
        </span>
        <span className="jcode-pending__label">{text}</span>
      </div>
    </div>
  )
}
