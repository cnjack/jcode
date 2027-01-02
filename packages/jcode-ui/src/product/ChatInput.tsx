/**
 * ChatInput — the jcode product composer.
 *
 * Layers the jcode product UI on top of the ChatRuntime actions:
 *   - autosizing textarea, send / queue / stop, IME-safe Enter
 *   - slash-command menu (keyboard-navigable)
 *   - MODE picker (approval / plan / auto / full_access)
 *   - MODEL picker (current / favorites / all-providers with capability dots,
 *     context-limit subline, and a Manage Models dialog)
 *   - EFFORT picker (per-model reasoning effort)
 *   - "+" menu (attach images, slash insert, Goal arming)
 *   - image attachments (paste + picker + drag/drop thumbnails)
 *   - generic file drops as explicit path context for the agent
 *   - type-ahead queue chips
 *   - keyboard shortcuts (⌘L focus, Esc to close dialogs)
 *   - click-outside handling
 *
 * Send/stop/queue + token snapshot come from the jcode-ui ChatRuntime
 * (RuntimeProvider); provider/model/mode state, slash commands, workspace and
 * goal actions arrive through the `ProductComposerHost` prop, so the component
 * carries no Redux / fetch / Tauri / i18next imports of its own.
 */

import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import type { KeyboardEvent as ReactKeyboardEvent, MouseEvent as ReactMouseEvent, ReactNode } from 'react'
import { createPortal } from 'react-dom'
import {
  HandRaisedIcon,
  ShieldExclamationIcon,
  ClipboardDocumentListIcon,
  DocumentMagnifyingGlassIcon,
  ViewfinderCircleIcon,
  PlusIcon,
  FolderPlusIcon,
  PaperClipIcon,
  ClockIcon,
  XMarkIcon,
  ChevronDownIcon,
  StopIcon,
  PaperAirplaneIcon,
  MagnifyingGlassIcon,
  SquaresPlusIcon,
  PhotoIcon,
  WrenchScrewdriverIcon,
  CheckIcon,
  StarIcon,
  SparklesIcon,
  CpuChipIcon,
  ArrowUpTrayIcon,
} from '@heroicons/react/24/outline'
import { StarIcon as StarIconSolid, CheckCircleIcon } from '@heroicons/react/24/solid'
import { useRuntimeActions, useRuntimeState } from 'jcode-ui-core/runtime'
import type { ChatImage as RuntimeChatImage } from 'jcode-ui-core'
import type { PendingAttachmentItem } from 'jcode-ui-core/primitives'
import { AttachmentList, PendingAttachmentList } from '../components/Attachment.js'
import type { ProductComposerHost } from './host.js'
import type { ProductComposerStrings } from './strings.js'
import { useComposerStrings } from './useComposerStrings.js'
import { readDraft, writeDraft } from './drafts.js'
import { BranchPicker } from './BranchPicker.js'
import { ProviderIcon } from './ProviderIcon.js'
import { WorkspacePicker } from './WorkspacePicker.js'
import type {
  AgentMode,
  ModelInfo,
  ProviderInfo,
  SlashCommandInfo,
  TaskStats,
} from './types.js'

// ─── Props ──────────────────────────────────────────────────────────────────

export interface ProductChatInputProps {
  /** Optional host-owned, in-memory handoff buffer. Never serialized to browser storage. */
  attachmentDraft?: { current?: { key: string; images: RuntimeChatImage[]; files: PendingDroppedFile[] } }
  /** Host state + actions projection (see host.ts). */
  host: ProductComposerHost
  /** Fired when the user dispatches a message (sent now or queued mid-turn). */
  onSent?: () => void
  /** Direction for workspace/branch panels. Welcome opens downward. */
  pickerPlacement?: 'top' | 'bottom'
  /**
   * Elevate the whole composer into a bordered, shadowed card (welcome /
   * new-task screen). Docked conversation composers stay recessed.
   */
  elevated?: boolean
  /**
   * Host-owned context control rendered in the welcome composer's upper-left.
   * Supplying it replaces the desktop-only Workspace + Branch pickers while
   * keeping the rest of the product composer identical.
   */
  contextHeader?: ReactNode
  /** Hide Manage Models when the host has no persistence API for that action. */
  modelManagement?: boolean
  /** Hide favorite affordances when the host cannot persist favorites. */
  modelFavorites?: boolean
  /** Hide model selection when the current conversation cannot change models. */
  modelSelection?: boolean
  /** Hide mode selection when the current conversation cannot change modes. */
  modeSelection?: boolean
  /** Hide reasoning effort when the current conversation cannot change effort. */
  effortSelection?: boolean
  /** Keep drafting/context selection available while the host cannot submit. */
  sendDisabled?: boolean
  /** Keep the local editor mounted and replace session actions with a connection notice. */
  draftOnly?: { notice: ReactNode }
}

// ─── Constants ──────────────────────────────────────────────────────────────

type ModeValue = AgentMode
interface ModeDef {
  value: ModeValue
  /** Keys into ProductComposerStrings (resolved at render). */
  labelKey: 'modeApproval' | 'modePlan' | 'modeAuto' | 'modeFullAccess'
  subKey: 'modeApprovalSub' | 'modePlanSub' | 'modeAutoSub' | 'modeFullAccessSub'
  risk: 'neutral' | 'plan' | 'info' | 'danger'
  Icon: typeof HandRaisedIcon
}

interface PopupOffset {
  x: number
  y: number
}

/**
 * Keep an anchor-positioned composer popup inside the visual viewport.
 *
 * Mobile WebViews can place a toolbar trigger close enough to an edge that an
 * otherwise responsive popup still starts outside the screen.  Measuring the
 * rendered panel lets every host keep the natural trigger attachment while a
 * small transform resolves collisions on all four sides (including when the
 * software keyboard changes the visual viewport).
 */
function useViewportPopup(open: boolean, gutter = 12) {
  const ref = useRef<HTMLDivElement>(null)
  const offsetRef = useRef<PopupOffset>({ x: 0, y: 0 })
  const [offset, setOffset] = useState<PopupOffset>({ x: 0, y: 0 })

  useLayoutEffect(() => {
    if (!open) {
      offsetRef.current = { x: 0, y: 0 }
      setOffset({ x: 0, y: 0 })
      return
    }

    const panel = ref.current
    if (!panel) return

    const update = () => {
      const rect = panel.getBoundingClientRect()
      const current = offsetRef.current
      const viewport = window.visualViewport
      const viewportLeft = viewport?.offsetLeft ?? 0
      const viewportTop = viewport?.offsetTop ?? 0
      const viewportRight = viewportLeft + (viewport?.width ?? window.innerWidth)
      const viewportBottom = viewportTop + (viewport?.height ?? window.innerHeight)
      const baseLeft = rect.left - current.x
      const baseRight = rect.right - current.x
      const baseTop = rect.top - current.y
      const baseBottom = rect.bottom - current.y

      let x = 0
      let y = 0
      if (baseLeft < viewportLeft + gutter) x = viewportLeft + gutter - baseLeft
      else if (baseRight > viewportRight - gutter) x = viewportRight - gutter - baseRight
      if (baseTop < viewportTop + gutter) y = viewportTop + gutter - baseTop
      else if (baseBottom > viewportBottom - gutter) y = viewportBottom - gutter - baseBottom

      const next = { x: Math.round(x), y: Math.round(y) }
      if (next.x === current.x && next.y === current.y) return
      offsetRef.current = next
      setOffset(next)
    }

    update()
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(update)
    observer?.observe(panel)
    window.addEventListener('resize', update)
    window.visualViewport?.addEventListener('resize', update)
    window.visualViewport?.addEventListener('scroll', update)
    return () => {
      observer?.disconnect()
      window.removeEventListener('resize', update)
      window.visualViewport?.removeEventListener('resize', update)
      window.visualViewport?.removeEventListener('scroll', update)
    }
  }, [gutter, open])

  return {
    ref,
    style: offset.x || offset.y ? { transform: `translate(${offset.x}px, ${offset.y}px)` } : undefined,
  }
}

const MODE_DEFS: ModeDef[] = [
  { value: 'approval', labelKey: 'modeApproval', subKey: 'modeApprovalSub', risk: 'neutral', Icon: HandRaisedIcon },
  { value: 'plan', labelKey: 'modePlan', subKey: 'modePlanSub', risk: 'plan', Icon: ClipboardDocumentListIcon },
  { value: 'auto', labelKey: 'modeAuto', subKey: 'modeAutoSub', risk: 'info', Icon: SparklesIcon },
  { value: 'full_access', labelKey: 'modeFullAccess', subKey: 'modeFullAccessSub', risk: 'danger', Icon: ShieldExclamationIcon },
]

const STANDARD_EFFORT_OPTIONS = ['minimal', 'low', 'medium', 'high', 'xhigh', 'max']
const MAX_IMAGE_BYTES = 10 * 1024 * 1024
const MAX_UPLOAD_BYTES = 100 * 1024 * 1024

interface PendingDroppedFile {
  id: string
  name: string
  size?: number
  mediaType?: string
  /** Browser files need uploading; native Desktop drops already have a readable path. */
  file?: File
  path?: string
  uploadedPath?: string
  uploading?: boolean
  error?: string
}

let droppedFileID = 0

function nextDroppedFileID(): string {
  droppedFileID += 1
  return `dropped_file_${Date.now().toString(36)}_${droppedFileID.toString(36)}`
}

function droppedFileName(path: string): string {
  const parts = path.replace(/\\/g, '/').split('/').filter(Boolean)
  return parts.at(-1) || path || 'attachment'
}

/**
 * Model-facing metadata stays fixed English, matching JCode's system/reminder
 * prompts. Only visible composer chrome follows the selected UI locale.
 */
export function droppedFilePrompt(path: string): string {
  return `[File Drop]\nThe user dragged a file into the input.\nPath: ${JSON.stringify(path)}`
}

function modeLabel(strings: ProductComposerStrings, m: string): string {
  const def = MODE_DEFS.find((d) => d.value === m)
  return strings[def ? def.labelKey : 'modeApproval']
}

// ─── Format helpers ─────────────────────────────────────────────────────────

/** Compact context-limit label: 200000 → "200K", 1000000 → "1M". */
function formatContext(limit?: number): string | null {
  if (!limit || limit <= 0) return null
  if (limit >= 1_000_000) {
    const m = limit / 1_000_000
    return (Number.isInteger(m) ? String(m) : m.toFixed(1)) + 'M'
  }
  if (limit >= 1000) return Math.round(limit / 1000) + 'K'
  return String(limit)
}

/** "claude-sonnet-4-5 · 200K". */
function modelSubline(modelId: string, info?: { context_limit?: number }): string {
  const parts = [modelId]
  const ctx = formatContext(info?.context_limit)
  if (ctx) parts.push(ctx)
  return parts.join(' · ')
}

/** The models endpoint is a capability catalog, not a chat-only list. Keep
 * image-only entries out of the conversation picker. Missing modalities are
 * treated as legacy text output for backward-compatible hosts. */
function isChatModel(model: ModelInfo): boolean {
  const outputsText = model.output_modalities?.includes('text') ?? true
  return model.tool_call === true && outputsText
}

function acceptsImageInput(model?: ModelInfo): boolean {
  return model?.input_modalities?.includes('image') ?? !!model?.image_support
}

function generatesImages(model?: ModelInfo): boolean {
  return !!model?.output_modalities?.includes('image')
}

/**
 * Slash token at the cursor: walks back from the caret to the nearest "/" with
 * no whitespace in between, then decides whether that "/" can start a command.
 * It can when the char before it is NOT a word/path char [A-Za-z0-9_/.-] — i.e.
 * start of text, whitespace, CJK, or punctuation. That admits "see /goal" and
 * "帮我/goal" (CJK text rarely has spaces) while excluding paths and URLs like
 * "/usr/bin" or "http://x/y". Returns the token start offset plus the filter
 * text typed after "/".
 */
function slashTokenAt(text: string, cursor: number): { start: number; filter: string } | null {
  for (let i = cursor - 1; i >= 0; i--) {
    const ch = text[i]
    if (/\s/.test(ch)) return null
    if (ch !== '/') continue
    if (i === 0 || !/[A-Za-z0-9_/.-]/.test(text[i - 1])) {
      return { start: i, filter: text.slice(i + 1, cursor) }
    }
    return null
  }
  return null
}

// ─── Component ──────────────────────────────────────────────────────────────

export function ChatInput({
  host,
  attachmentDraft,
  onSent,
  pickerPlacement = 'top',
  elevated = false,
  contextHeader,
  modelManagement = true,
  modelFavorites = true,
  modelSelection = true,
  modeSelection = true,
  effortSelection = true,
  sendDisabled: hostSendDisabled = false,
  draftOnly: draft,
}: ProductChatInputProps) {
  const strings = useComposerStrings(host)
  const draftOnly = !!draft
  const sendDisabled = hostSendDisabled || draftOnly

  // Runtime (timeline/queue + send/stop actions).
  const actions = useRuntimeActions()
  const { isRunning, queued, tokenSnapshot } = useRuntimeState()

  // Host (model/chat/workspace) state.
  const {
    providerName,
    modelName,
    mode,
    allowedModes,
    providers,
    favoriteModels,
    recentModels,
    imageSupport,
    effortOverrides,
    agents = [],
    agentName = '',
    slashCommands,
    hasMessages,
    goalArmed,
    sessionId: currentSessionId,
  } = host

  // Composer-local state. The input text initializes from the saved draft for
  // this conversation (covers remounts on welcome ↔ conversation crossing).
  const draftKey = host.delivery
    ? host.delivery.scope && currentSessionId ? host.delivery.scope + '/' + currentSessionId : ''
    : currentSessionId
  const [input, setInput] = useState(() => readDraft(draftKey))
  /** Pending vision images — same shape as the ChatRuntime `ChatImage` / AttachmentList. */
  const restored = attachmentDraft?.current?.key === draftKey ? attachmentDraft.current : undefined
  const [pendingImages, setPendingImages] = useState<RuntimeChatImage[]>(() => restored?.images ?? [])
  const [pendingFiles, setPendingFiles] = useState<PendingDroppedFile[]>(() => restored?.files ?? [])
  // Capture only attachments for the current draft. A workspace switch must
  // not copy the previous render's files into the incoming session.
  const attachmentKey = useRef(draftKey)
  useLayoutEffect(() => {
    const same = attachmentKey.current === draftKey
    attachmentKey.current = draftKey
    if (attachmentDraft && same) {
      attachmentDraft.current = { key: draftKey, images: pendingImages, files: pendingFiles }
    }
  }, [draftKey, pendingImages, pendingFiles, attachmentDraft])
  const [isUploadingFiles, setIsUploadingFiles] = useState(false)
  const [showSlashMenu, setShowSlashMenu] = useState(false)
  const [slashFilter, setSlashFilter] = useState('')
  const [selectedSlashIdx, setSelectedSlashIdx] = useState(0)
  const [showModelPicker, setShowModelPicker] = useState(false)
  const [showModePicker, setShowModePicker] = useState(false)
  const [showEffortPicker, setShowEffortPicker] = useState(false)
  const [showAgentPicker, setShowAgentPicker] = useState(false)
  const [showAddMenu, setShowAddMenu] = useState(false)
  const [showManageModels, setShowManageModels] = useState(false)
  const [smallerWindow, setSmallerWindow] = useState<{
    provider: string; model: string; current: number; target: number; usable?: number; fixed?: number
  } | null>(null)
  const [showContextPopup, setShowContextPopup] = useState(false)
  const [taskStats, setTaskStats] = useState<TaskStats | null>(null)
  const [taskStatsLoading, setTaskStatsLoading] = useState(false)
  const [modelFilter, setModelFilter] = useState('')
  const [isDroppingFiles, setIsDroppingFiles] = useState(false)

  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const fileInputRef = useRef<HTMLInputElement>(null)
  const containerRef = useRef<HTMLDivElement>(null)
  const dragDepthRef = useRef(0)
  const currentSessionRef = useRef(currentSessionId)
  const composerSessionRef = useRef({ id: currentSessionId, key: draftKey })
  const composerGenerationRef = useRef(0)
  if (composerSessionRef.current.id !== currentSessionId || composerSessionRef.current.key !== draftKey) {
    composerSessionRef.current = { id: currentSessionId, key: draftKey }
    composerGenerationRef.current += 1
  }
  currentSessionRef.current = currentSessionId
  const addPopup = useViewportPopup(showAddMenu)
  const modePopup = useViewportPopup(showModePicker)
  const modelPopup = useViewportPopup(showModelPicker)
  const effortPopup = useViewportPopup(showEffortPicker)
  const agentPopup = useViewportPopup(showAgentPicker)

  function handleAddMenuKeyDown(event: ReactKeyboardEvent<HTMLDivElement>) {
    if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) return
    const items = Array.from(event.currentTarget.querySelectorAll<HTMLElement>('[role^="menuitem"]'))
    if (items.length === 0) return
    event.preventDefault()
    const current = items.indexOf(document.activeElement as HTMLElement)
    let next = 0
    if (event.key === 'End') next = items.length - 1
    else if (event.key === 'ArrowUp') next = current <= 0 ? items.length - 1 : current - 1
    else if (event.key === 'ArrowDown') next = current < 0 || current === items.length - 1 ? 0 : current + 1
    items[next]?.focus()
  }

  // ─── Derived model catalog ────────────────────────────────────────────────

  function modelInfoFor(provider: string, model: string): ModelInfo | undefined {
    const p = providers.find((x) => x.id === provider)
    return p?.models.find((m) => m.id === model)
  }

  function providerInfoFor(provider: string): ProviderInfo | undefined {
    return providers.find((x) => x.id === provider)
  }

  function getModelDisplayName(providerId: string, modelId: string): string {
    return modelInfoFor(providerId, modelId)?.name || modelId
  }

  // Filtered providers + models (search box). Used by both the picker and the
  // Manage dialog.
  const filteredProviders: ProviderInfo[] = useMemo(() => {
    const filter = modelFilter.trim().toLowerCase()
    if (!filter) return providers
    return providers
      .map((p) => ({
        ...p,
        models: p.models.filter(
          (m) =>
            (m.name || m.id).toLowerCase().includes(filter) ||
            p.name.toLowerCase().includes(filter),
        ),
      }))
      .filter((p) => p.models.length > 0)
  }, [providers, modelFilter])

  // The picker lists only enabled models; the Manage dialog shows all.
  const pickerProviders = useMemo(
    () =>
      filteredProviders
        .map((p) => ({ ...p, models: p.models.filter((m) => m.enabled === true && isChatModel(m)) }))
        .filter((p) => p.models.length > 0),
    [filteredProviders],
  )

  const favoriteModelRefs = useMemo(() => {
    const q = modelFilter.trim().toLowerCase()
    const favSet = new Set(favoriteModels)
    return recentModels.filter((r) => {
      if (!favSet.has(`${r.provider}/${r.model}`)) return false
      if (providerName === r.provider && modelName === r.model) return false
      const model = modelInfoFor(r.provider, r.model)
      if (model?.enabled !== true || !isChatModel(model)) return false
      if (!q) return true
      const name = getModelDisplayName(r.provider, r.model).toLowerCase()
      return name.includes(q) || r.provider.toLowerCase().includes(q)
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [favoriteModels, recentModels, modelFilter, providerName, modelName, providers])

  const currentModelInfo = useMemo(
    () => modelInfoFor(providerName, modelName),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [providerName, modelName, providers],
  )

  const effortKey = `${providerName}/${modelName}`
  const currentEffort = effortOverrides[effortKey] ?? ''

  // Reasoning-effort levels the current model advertises. Some custom and
  // OpenAI-compatible models only expose a broad `reasoning` flag, so fall back
  // to the backend-accepted standard tiers and keep an existing override visible.
  const currentEffortOptions: string[] = useMemo(() => {
    const values = new Set<string>()
    const info = currentModelInfo
    for (const o of info?.reasoning_options ?? []) {
      if (o.type === 'effort') {
        for (const v of o.values ?? []) values.add(v)
      }
    }
    if (values.size === 0 && (info?.reasoning || currentEffort)) {
      for (const v of STANDARD_EFFORT_OPTIONS) values.add(v)
    }
    if (currentEffort) values.add(currentEffort)
    return [...values]
  }, [currentEffort, currentModelInfo])
  const showEffortControl = currentEffortOptions.length > 0

  const manageVisibleCount = filteredProviders.reduce(
    (n, p) => n + p.models.filter((m) => m.enabled === true).length,
    0,
  )
  const manageTotalCount = providers.reduce((n, p) => n + p.models.length, 0)

  // Local pseudo-command: "/goal" arms Goal mode (same as the "+" menu entry)
  // instead of inserting text. Compared by object identity in applySlashCommand.
  const goalSlashCmd = useMemo<SlashCommandInfo>(
    () => ({ slash: '/goal', description: strings.goalSlashDesc, type: 'builtin' }),
    [strings],
  )

  const filteredSlashCommands = useMemo(() => {
    const filter = slashFilter.toLowerCase()
    const backend = slashCommands.filter((s) => s.slash.toLowerCase().startsWith('/' + filter))
    // Prepend the local /goal entry unless the backend ships a real one.
    if ('/goal'.startsWith('/' + filter) && !backend.some((s) => s.slash === '/goal')) {
      return [goalSlashCmd, ...backend]
    }
    return backend
  }, [slashCommands, slashFilter, goalSlashCmd])

  // Context-fill ring (token usage %).
  const ctxRingCirc = 2 * Math.PI * 6.4
  const tokenPct = tokenSnapshot && tokenSnapshot.model_context_limit > 0
    ? Math.min(100, Math.max(0, Math.round((tokenSnapshot.total_tokens / tokenSnapshot.model_context_limit) * 100)))
    : 0
  const ctxRingOffset = ctxRingCirc * (1 - tokenPct / 100)
  const ctxRingColor = tokenPct >= 90 ? 'var(--color-destructive)' : 'var(--color-primary)'
  const showContext = hasMessages && !!currentSessionId
  const currentWindow = providers.find(p => p.id === providerName)?.models.find(m => m.id === modelName)?.context_limit
  const hasUsage = !!tokenSnapshot && tokenSnapshot.total_tokens > 0

  useLayoutEffect(() => {
    setSmallerWindow(null)
    setShowContextPopup(false)
    setTaskStats(null)
    setTaskStatsLoading(false)
  }, [currentSessionId, providerName, modelName])

  async function toggleContextPopup() {
    setShowContextPopup((v) => !v)
    if (!showContextPopup && currentSessionId) {
      setTaskStatsLoading(true)
      const generation = composerGenerationRef.current
      const stats = await host.fetchTaskStats(currentSessionId)
      if (generation !== composerGenerationRef.current) return
      setTaskStats(stats)
      setTaskStatsLoading(false)
    }
  }

  // ─── Autosize ─────────────────────────────────────────────────────────────

  const autoResize = useCallback(() => {
    const el = textareaRef.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, 160)}px`
  }, [])

  useLayoutEffect(() => {
    autoResize()
  }, [input, autoResize])

  // ─── Per-conversation draft persistence ───────────────────────────────────
  // liveRef always holds the latest {sessionId, text} so the switch effect can
  // flush the outgoing conversation's draft before loading the incoming one.
  const draftLiveRef = useRef({ key: draftKey, text: input, sessionId: currentSessionId })
  const saving = useRef(false)
  if (draftLiveRef.current.key === draftKey && draftLiveRef.current.sessionId === currentSessionId) {
    draftLiveRef.current.text = input
  }

  useLayoutEffect(() => {
    const prev = draftLiveRef.current
    if (prev.key === draftKey && prev.sessionId === currentSessionId) return
    writeDraft(prev.key, prev.text)
    const initializing = !prev.key && prev.sessionId === currentSessionId
    const text = (initializing && prev.text) || readDraft(draftKey)
    draftLiveRef.current = { key: draftKey, text, sessionId: currentSessionId }
    setInput(text)
    if (!initializing) {
      // The editor stays mounted across conversations. Drop pickers and
      // pending actions tied to the old draft before the next paint.
      setShowSlashMenu(false)
      setShowModelPicker(false)
      setShowModePicker(false)
      setShowEffortPicker(false)
      setShowAgentPicker(false)
      setShowAddMenu(false)
      setShowManageModels(false)
      setModelFilter('')
      setPendingImages([])
      setPendingFiles([])
      setIsUploadingFiles(false)
    }
  }, [draftKey, currentSessionId])

  useEffect(() => {
    const flush = () => writeDraft(draftLiveRef.current.key, draftLiveRef.current.text)
    window.addEventListener('pagehide', flush)
    return () => {
      window.removeEventListener('pagehide', flush)
      flush()
    }
  }, [])

  // ─── Send / queue ─────────────────────────────────────────────────────────

  const trimmed = input.trim()
  const goal = !isRunning && ((goalArmed && !!trimmed && !trimmed.startsWith('/')) || trimmed === '/goal' || trimmed.startsWith('/goal '))
  const goalConflict = goal && host.historyPicker?.goalConflict
  const send = useCallback(async (draft = false) => {
    if (sendDisabled || saving.current) return
    const composerGeneration = composerGenerationRef.current
    const text = input.trim()
    if (!text && pendingImages.length === 0 && pendingFiles.length === 0) return
    const hasFilesToUpload = pendingFiles.some((item) => !item.path && !item.uploadedPath)
    if (isUploadingFiles) return
    // Local commands retain the host runtime's existing foreground semantics.
    if (goalConflict && !draft) return
    if (host.delivery && (draft || !goal)) {
      saving.current = true
      setIsUploadingFiles(true)
      try {
        const saved = await host.delivery.submit(currentSessionId, {
          text: text || (pendingFiles.length ? '' : strings.attachedImages),
          images: pendingImages.length ? pendingImages : undefined,
          files: pendingFiles.map(item => ({ name: item.name, file: item.file, path: item.path || item.uploadedPath })),
        }, draft)
        if (!saved) return
        if (attachmentDraft?.current?.key === draftKey) {
          const pending = attachmentDraft.current
          pending.images = pending.images.filter(image => !pendingImages.includes(image))
          pending.files = pending.files.filter(file => !pendingFiles.includes(file))
        }
        // A switch flushes the old text, and may already have flushed a
        // newer draft under the same key by the time this promise resolves.
        if (readDraft(draftKey) === input) writeDraft(draftKey, '')
        if (currentSessionRef.current !== currentSessionId || composerGenerationRef.current !== composerGeneration) return
        if (draftLiveRef.current.text === input) {
          draftLiveRef.current.text = ''
          setInput('')
        }
        // FileReader and native drops can finish during the durable write.
        setPendingImages(current => current.filter(image => !pendingImages.includes(image)))
        setPendingFiles(current => current.filter(file => !pendingFiles.includes(file)))
        setShowSlashMenu(false)
        if (!draft) onSent?.()
      } finally {
        saving.current = false
        setIsUploadingFiles(false)
      }
      return
    }
    if (isRunning && hasFilesToUpload) return

    let completedFiles = pendingFiles
    const filesToUpload = completedFiles.filter((item) => !item.path && !item.uploadedPath)
    if (filesToUpload.length > 0) {
      if (!currentSessionId || !host.uploadDroppedFile) {
        setPendingFiles((current) => current.map((item) =>
          item.path || item.uploadedPath ? item : {
            ...item,
            uploading: false,
            error: strings.fileUploadUnavailable,
          },
        ))
        return
      }
      const targetSessionID = currentSessionId
      setIsUploadingFiles(true)
      completedFiles = completedFiles.map((item) => ({
        ...item,
        uploading: !item.path && !item.uploadedPath,
        error: undefined,
      }))
      setPendingFiles(completedFiles)
      let failed = false
      for (const pending of filesToUpload) {
        let next = pending
        if (!pending.file) {
          next = { ...pending, uploading: false, error: strings.fileUploadUnavailable }
          failed = true
        } else if (pending.file.size > MAX_UPLOAD_BYTES) {
          next = { ...pending, uploading: false, error: strings.fileTooLarge }
          failed = true
        } else {
          try {
            const uploaded = await host.uploadDroppedFile(targetSessionID, pending.file)
            if (currentSessionRef.current !== targetSessionID || composerGenerationRef.current !== composerGeneration) return
            next = { ...pending, uploadedPath: uploaded.path, uploading: false, error: undefined }
          } catch {
            if (currentSessionRef.current !== targetSessionID || composerGenerationRef.current !== composerGeneration) return
            next = { ...pending, uploading: false, error: strings.fileUploadFailed }
            failed = true
          }
        }
        completedFiles = completedFiles.map((item) => item.id === pending.id ? next : item)
        setPendingFiles(completedFiles)
      }
      setIsUploadingFiles(false)
      if (failed || currentSessionRef.current !== targetSessionID || composerGenerationRef.current !== composerGeneration) return
    }

    const images: RuntimeChatImage[] | undefined =
      pendingImages.length > 0
        ? pendingImages.map((i) => ({ data: i.data, media_type: i.media_type, name: i.name }))
        : undefined
    const fileContext = completedFiles
      .map((item) => item.path || item.uploadedPath)
      .filter((path): path is string => !!path)
      .map(droppedFilePrompt)
      .filter(Boolean)
      .join('\n\n')
    const body = [text, fileContext].filter(Boolean).join('\n\n') || strings.attachedImages
    if (currentSessionRef.current !== currentSessionId || composerGenerationRef.current !== composerGeneration) return
    draftLiveRef.current.text = ''
    writeDraft(draftKey, '')
    if (isRunning) {
      actions.enqueueMessage(body, images)
    } else {
      actions.sendMessage(body, images)
    }
    setInput('')
    setPendingImages([])
    setPendingFiles([])
    setShowSlashMenu(false)
    onSent?.()
  }, [actions, attachmentDraft, currentSessionId, draftKey, goal, goalConflict, host.delivery, host.uploadDroppedFile, input, isRunning, isUploadingFiles, onSent, pendingFiles, pendingImages, strings, sendDisabled])

  // ─── Model / mode selection ───────────────────────────────────────────────

  async function selectModel(provider: string, model: string) {
    setShowModelPicker(false)
    setShowEffortPicker(false)
    setModelFilter('')
    const target = providers.find(p => p.id === provider)?.models.find(m => m.id === model)
    const current = currentWindow || tokenSnapshot?.model_context_limit
    if (hasMessages && current && target?.context_limit && target.context_limit < current) {
      const selection = { provider, model, current, target: target.context_limit, usable: target.usable_input }
      setSmallerWindow(selection)
      const stats = await host.fetchTaskStats(currentSessionId).catch(() => null)
      if (stats?.context) {
        const context = stats.context
        const fixed = context.system_prompt_tokens + context.system_tools_tokens + context.mcp_tools_tokens + context.skills_tokens
        setSmallerWindow(active => active === selection ? { ...selection, fixed } : active)
      }
      return
    }
    setSmallerWindow(null)
    // The host persists + updates its store; failures are reconciled by the
    // next status poll.
    await host.selectModel(provider, model)
  }

  async function selectMode(next: ModeValue) {
    setShowModePicker(false)
    await host.selectMode(next)
  }

  async function selectAgent(name: string) {
    setShowAgentPicker(false)
    await host.selectAgent?.(name)
  }

  async function pickEffort(effort: string) {
    setShowEffortPicker(false)
    await host.setEffort(providerName, modelName, effort)
  }

  // ─── Slash commands ───────────────────────────────────────────────────────

  /** Recompute slash-menu visibility from the text + caret (mid-text aware). */
  function updateSlashState(text: string, cursor: number) {
    const tok = slashTokenAt(text, cursor)
    if (tok) {
      setSlashFilter(tok.filter)
      setShowSlashMenu(true)
      setSelectedSlashIdx(0)
    } else {
      setShowSlashMenu(false)
    }
  }

  function applySlashCommand(cmd: SlashCommandInfo) {
    const el = textareaRef.current
    const cursor = el ? el.selectionStart : input.length
    const tok = slashTokenAt(input, cursor)
    if (cmd === goalSlashCmd) {
      // "/goal" is a mode toggle, not message text: arm Goal mode and strip the
      // typed token so the surrounding message stays intact.
      host.setGoalArmed(true)
      if (tok) {
        const next = input.slice(0, tok.start) + input.slice(cursor)
        setInput(next)
        requestAnimationFrame(() => {
          el?.focus()
          el?.setSelectionRange(tok.start, tok.start)
        })
      } else {
        requestAnimationFrame(() => el?.focus())
      }
    } else if (tok) {
      // Replace only the "/filter" token at the caret; keep the rest of the draft.
      const next = input.slice(0, tok.start) + cmd.slash + ' ' + input.slice(cursor)
      setInput(next)
      const pos = tok.start + cmd.slash.length + 1
      requestAnimationFrame(() => {
        el?.focus()
        el?.setSelectionRange(pos, pos)
      })
    } else {
      setInput(cmd.slash + ' ')
      requestAnimationFrame(() => el?.focus())
    }
    setShowSlashMenu(false)
  }

  function selectFirstFiltered() {
    const p = pickerProviders[0]
    const m = p?.models[0]
    if (p && m) void selectModel(p.id, m.id)
  }

  // ─── Image attachments ────────────────────────────────────────────────────

  const addImageFile = useCallback((file: File) => {
    const targetSessionID = currentSessionRef.current
    const composerGeneration = composerGenerationRef.current
    const reader = new FileReader()
    reader.onload = () => {
      if (currentSessionRef.current !== targetSessionID || composerGenerationRef.current !== composerGeneration) return
      const result = reader.result as string
      const commaIdx = result.indexOf(',')
      if (commaIdx < 0) return
      const base64Data = result.substring(commaIdx + 1)
      setPendingImages((prev) => [
        ...prev,
        { data: base64Data, media_type: file.type, name: file.name || undefined },
      ])
    }
    reader.readAsDataURL(file)
  }, [])

  const ingestBrowserFiles = useCallback((files: Iterable<File>) => {
    if (host.stageAttachments) { host.stageAttachments(Array.from(files)); return }
    if (isUploadingFiles) return
    const pending: PendingDroppedFile[] = []
    for (const file of files) {
      if (imageSupport && file.type.startsWith('image/') && file.size <= MAX_IMAGE_BYTES) {
        addImageFile(file)
        continue
      }
      const exposedPath = (file as File & { path?: string }).path
      if (exposedPath) {
        pending.push({
          id: nextDroppedFileID(),
          name: file.name || droppedFileName(exposedPath),
          size: file.size,
          mediaType: file.type || undefined,
          path: exposedPath,
        })
        continue
      }
      pending.push({
        id: nextDroppedFileID(),
        name: file.name || 'attachment',
        size: file.size,
        mediaType: file.type || undefined,
        file,
        error: file.size > MAX_UPLOAD_BYTES ? strings.fileTooLarge : undefined,
      })
    }
    if (pending.length > 0) setPendingFiles((current) => [...current, ...pending])
  }, [addImageFile, host.stageAttachments, imageSupport, isUploadingFiles, strings.fileTooLarge])

  const ingestNativePaths = useCallback(async (paths: string[]) => {
    if (isUploadingFiles) return
    const targetSessionID = currentSessionRef.current
    const composerGeneration = composerGenerationRef.current
    const results = await Promise.all(paths.map(async (path) => {
      if (!imageSupport || !host.readDroppedImage) return { path, image: null }
      try {
        return { path, image: await host.readDroppedImage(path) }
      } catch {
        return { path, image: null }
      }
    }))
    if (currentSessionRef.current !== targetSessionID || composerGenerationRef.current !== composerGeneration) return
    const images = results.flatMap(({ image }) => image ? [{
      data: image.data,
      media_type: image.media_type,
      name: image.name,
    }] : [])
    if (images.length > 0) setPendingImages((current) => [...current, ...images])
    const files = results.flatMap(({ path, image }) => image ? [] : [{
      id: nextDroppedFileID(),
      name: droppedFileName(path),
      path,
    }])
    if (files.length > 0) setPendingFiles((current) => [...current, ...files])
    requestAnimationFrame(() => textareaRef.current?.focus())
  }, [host.readDroppedImage, imageSupport, isUploadingFiles])

  useEffect(() => {
    if (draftOnly || !host.listenForFileDrops) return
    let active = true
    let unlisten: (() => void) | undefined
    void host.listenForFileDrops((event) => {
      if (!active) return
      // Native callbacks bypass DOM event targeting while the host freezes a view.
      if (event.type === 'leave' || containerRef.current?.closest('[inert]')) {
        setIsDroppingFiles(false)
        return
      }
      const rect = containerRef.current?.getBoundingClientRect()
      const inside = !!rect && event.x >= rect.left && event.x <= rect.right &&
        event.y >= rect.top && event.y <= rect.bottom
      if (event.type === 'drop') {
        setIsDroppingFiles(false)
        if (inside && event.paths.length > 0) void ingestNativePaths(event.paths)
        return
      }
      setIsDroppingFiles(inside)
    }).then((dispose) => {
      if (active) unlisten = dispose
      else dispose()
    }).catch(() => {
      if (active) setIsDroppingFiles(false)
    })
    return () => {
      active = false
      unlisten?.()
    }
  }, [draftOnly, host.listenForFileDrops, ingestNativePaths])

  function handleDragOver(e: React.DragEvent<HTMLDivElement>) {
    if (!Array.from(e.dataTransfer.types).includes('Files')) return
    e.preventDefault()
    e.dataTransfer.dropEffect = 'copy'
  }

  function handleDragEnter(e: React.DragEvent<HTMLDivElement>) {
    if (draftOnly || !Array.from(e.dataTransfer.types).includes('Files')) return
    e.preventDefault()
    dragDepthRef.current += 1
    setIsDroppingFiles(true)
  }

  function handleDragLeave(e: React.DragEvent<HTMLDivElement>) {
    e.preventDefault()
    dragDepthRef.current = Math.max(0, dragDepthRef.current - 1)
    if (dragDepthRef.current === 0) setIsDroppingFiles(false)
  }

  function handleFileDrop(e: React.DragEvent<HTMLDivElement>) {
    if (!Array.from(e.dataTransfer.types).includes('Files')) return
    e.preventDefault()
    dragDepthRef.current = 0
    setIsDroppingFiles(false)
    if (!draftOnly && e.dataTransfer.files.length > 0) ingestBrowserFiles(Array.from(e.dataTransfer.files))
  }

  function handlePaste(e: React.ClipboardEvent<HTMLTextAreaElement>) {
    if (draftOnly) return
    if (host.stageAttachments && e.clipboardData?.files.length) {
      e.preventDefault()
      host.stageAttachments(Array.from(e.clipboardData.files))
      return
    }
    if (!imageSupport) return
    const items = e.clipboardData?.items
    if (!items) return
    for (const item of Array.from(items)) {
      if (!item.type.startsWith('image/')) continue
      e.preventDefault()
      const file = item.getAsFile()
      if (file) addImageFile(file)
    }
  }

  function handleFileSelect(e: React.ChangeEvent<HTMLInputElement>) {
    const files = e.target.files
    if (!files) return
    ingestBrowserFiles(Array.from(files))
    e.target.value = ''
  }

  function removeImage(index: number) {
    setPendingImages((prev) => prev.filter((_, i) => i !== index))
  }

  function removePendingFile(id: string) {
    if (isUploadingFiles) return
    setPendingFiles((current) => current.filter((item) => item.id !== id))
  }

  function retryPendingFile(id: string) {
    if (isUploadingFiles) return
    setPendingFiles((current) => current.map((item) => item.id === id ? {
      ...item,
      uploadedPath: undefined,
      error: undefined,
    } : item))
  }

  function triggerFileUpload() {
    fileInputRef.current?.click()
  }

  // ─── Input handling ───────────────────────────────────────────────────────

  function handleInput(e: React.ChangeEvent<HTMLTextAreaElement>) {
    autoResize()
    const text = e.target.value
    setInput(text)
    updateSlashState(text, e.target.selectionStart ?? text.length)
  }

  /** Keep the menu in sync when the caret moves (click / arrow keys). */
  function handleSelect(e: React.SyntheticEvent<HTMLTextAreaElement>) {
    const el = e.currentTarget
    updateSlashState(el.value, el.selectionStart ?? el.value.length)
  }

  function insertToken(char: string) {
    setShowAddMenu(false)
    const el = textareaRef.current
    const start = el ? el.selectionStart : input.length
    const end = el ? el.selectionEnd : input.length
    const next = input.slice(0, start) + char + input.slice(end)
    setInput(next)
    requestAnimationFrame(() => {
      el?.focus()
      const pos = start + char.length
      el?.setSelectionRange(pos, pos)
      // Re-run slash-menu logic if "/" was inserted.
      if (char === '/') updateSlashState(next, pos)
    })
  }

  function handleKeyDown(e: ReactKeyboardEvent<HTMLTextAreaElement>) {
    // IME composition owns every key while active.
    if (e.nativeEvent.isComposing || e.keyCode === 229) return

    // Esc closes dialogs first.
    if (e.key === 'Escape') {
      if (showManageModels) {
        e.preventDefault()
        setShowManageModels(false)
        setModelFilter('')
        return
      }
      if (showModelPicker) {
        e.preventDefault()
        setShowModelPicker(false)
        return
      }
      if (showAgentPicker) {
        e.preventDefault()
        setShowAgentPicker(false)
        return
      }
      if (showSlashMenu) {
        e.preventDefault()
        setShowSlashMenu(false)
        return
      }
    }

    if (showSlashMenu && !draftOnly) {
      if (e.key === 'ArrowDown') {
        e.preventDefault()
        setSelectedSlashIdx((i) => Math.min(i + 1, filteredSlashCommands.length - 1))
        return
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault()
        setSelectedSlashIdx((i) => Math.max(i - 1, 0))
        return
      }
      if (e.key === 'Enter' || e.key === 'Tab') {
        const cmd = filteredSlashCommands[selectedSlashIdx]
        if (cmd) {
          e.preventDefault()
          applySlashCommand(cmd)
          return
        }
      }
      if (e.key === 'Escape') {
        e.preventDefault()
        setShowSlashMenu(false)
        return
      }
    }

    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault()
      void send()
    }
  }

  // ─── Click-outside + global keys ──────────────────────────────────────────

  useEffect(() => {
    function onClick(e: globalThis.MouseEvent) {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setShowModelPicker(false)
        setShowModePicker(false)
        setShowAddMenu(false)
        setShowSlashMenu(false)
        setShowEffortPicker(false)
        setShowAgentPicker(false)
        setShowContextPopup(false)
        if (showManageModels) {
          setShowManageModels(false)
          setModelFilter('')
        }
      }
    }
    function onKey(e: globalThis.KeyboardEvent) {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'l') {
        e.preventDefault()
        textareaRef.current?.focus()
      }
      if (e.key === 'Escape') {
        setShowModePicker(false)
        setShowEffortPicker(false)
        setShowAddMenu(false)
        setShowContextPopup(false)
        if (showManageModels) {
          e.preventDefault()
          setShowManageModels(false)
          setModelFilter('')
        } else if (showModelPicker) {
          e.preventDefault()
          setShowModelPicker(false)
        } else if (showAgentPicker) {
          e.preventDefault()
          setShowAgentPicker(false)
        }
      }
    }
    document.addEventListener('click', onClick, true)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('click', onClick, true)
      document.removeEventListener('keydown', onKey)
    }
  }, [showAgentPicker, showManageModels, showModelPicker])

  // ─── Re-focus when a turn ends; drop images when the model can't accept them.

  const wasRunning = useRef(false)
  useEffect(() => {
    if (wasRunning.current && !isRunning) {
      textareaRef.current?.focus()
    }
    wasRunning.current = isRunning
  }, [isRunning])

  useEffect(() => {
    if (!imageSupport && pendingImages.length > 0) {
      setPendingImages([])
    }
  }, [imageSupport, pendingImages.length])

  // ─── Trigger helpers (mutually-exclusive open states) ─────────────────────

  const openAdd = () => {
    setShowAddMenu((v) => !v)
    setShowModelPicker(false)
    setShowModePicker(false)
    setShowAgentPicker(false)
  }
  const openMode = () => {
    setShowModePicker((v) => !v)
    setShowModelPicker(false)
    setShowAddMenu(false)
    setShowAgentPicker(false)
  }
  const openModel = () => {
    setShowModelPicker((v) => !v)
    setShowModePicker(false)
    setShowAddMenu(false)
    setShowEffortPicker(false)
    setShowAgentPicker(false)
  }
  const openEffort = () => {
    setShowEffortPicker((v) => !v)
    setShowModelPicker(false)
    setShowModePicker(false)
    setShowAddMenu(false)
    setShowAgentPicker(false)
  }
  const openAgent = () => {
    setShowAgentPicker((v) => !v)
    setShowModelPicker(false)
    setShowModePicker(false)
    setShowAddMenu(false)
    setShowEffortPicker(false)
  }

  const pendingFileItems = useMemo<PendingAttachmentItem[]>(() => pendingFiles.map((item) => ({
    attachment: {
      id: item.id,
      kind: 'file',
      name: item.name,
      size: item.size,
      media_type: item.mediaType,
      progress: item.uploading ? 0.5 : item.path || item.uploadedPath ? 1 : 0,
      error: item.error,
    },
    status: item.error ? 'error' : item.uploading ? 'uploading' : 'done',
    remove: () => removePendingFile(item.id),
    retry: () => retryPendingFile(item.id),
  })), [isUploadingFiles, pendingFiles])
  const hasFilesToUpload = pendingFiles.some((item) => !item.path && !item.uploadedPath)
  const hasPayload = input.trim().length > 0 || pendingImages.length > 0 || pendingFiles.length > 0
  const canSend = !goalConflict && !sendDisabled && hasPayload && !isUploadingFiles && (!isRunning || !!host.delivery || !hasFilesToUpload)
  const showSend = draftOnly || !isRunning || (hasPayload && (!!host.delivery || !hasFilesToUpload))
  const currentModeDef = MODE_DEFS.find((m) => m.value === mode) ?? MODE_DEFS[0]
  // Host-restricted mode list (M20 cloud ceiling): absent ⇒ all four modes.
  const modeDefs = allowedModes ? MODE_DEFS.filter((d) => allowedModes.includes(d.value)) : MODE_DEFS
  const modeRestricted = modeDefs.length < MODE_DEFS.length

  // ─── Render ───────────────────────────────────────────────────────────────

  // Welcome/new-task elevates the whole card; docked conversation stays flat.
  const isElevated = elevated || !hasMessages

  // Horizontal inset comes from the parent so the composer width matches the
  // message column exactly.
  return (
    <div
      ref={containerRef}
      className="jcode-product-composer relative w-full bg-transparent"
      style={{ padding: '8px 0 14px' }}
      onDragOver={handleDragOver}
      onDragEnter={handleDragEnter}
      onDragLeave={handleDragLeave}
      onDrop={handleFileDrop}
    >
      {!draftOnly && isDroppingFiles && (
        <div
          className="pointer-events-none absolute inset-0 z-[60] grid place-items-center rounded-[var(--radius-2xl)] border-2 border-dashed border-[var(--color-primary)] bg-[color-mix(in_srgb,var(--color-surface)_88%,transparent)] text-[var(--color-primary)] shadow-[var(--shadow-lg)]"
          aria-hidden="true"
        >
          <div className="flex items-center gap-2 rounded-[var(--radius-pill)] bg-[var(--color-surface)] px-4 py-2 text-sm font-medium shadow-[var(--shadow-md)]">
            <ArrowUpTrayIcon className="h-5 w-5" />
            <span>{strings.attachFiles}</span>
          </div>
        </div>
      )}
      {!draftOnly && host.delivery?.queue}
      {!draftOnly && goalConflict && <p role="alert" className="px-2 pb-1 text-xs text-[var(--color-muted-foreground)]">{goalConflict}</p>}
      {!draftOnly && host.delivery && isRunning && hasPayload && (
        <div className="flex justify-end px-2 pb-1">
          <button type="button" className="text-xs text-[var(--color-muted-foreground)] hover:underline"
            disabled={!canSend} onClick={() => void send(true)}>{host.delivery.saveDraftLabel}</button>
        </div>
      )}
      {!draftOnly && smallerWindow && (
        <div role="alert" className="mb-2 rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-muted)] p-2 text-xs text-[var(--color-foreground)]">
          <div className="font-medium">{strings.contextSmaller} · {smallerWindow.model}</div>
          <div className="mt-1 font-mono text-[var(--color-muted-foreground)]">
            {smallerWindow.current.toLocaleString()} → {smallerWindow.target.toLocaleString()}
            {smallerWindow.usable && <> · {strings.contextAvailable} {smallerWindow.usable.toLocaleString()}</>}
          </div>
          {smallerWindow.fixed !== undefined && (
            <div className="mt-1">
              {strings.contextFixed} ≈ {smallerWindow.fixed.toLocaleString()}
              {smallerWindow.usable && smallerWindow.fixed >= smallerWindow.usable && (
                <div className="text-[var(--color-destructive)]">{strings.contextInsufficient}</div>
              )}
            </div>
          )}
          <div className="mt-1 flex gap-3">
            <button type="button" className="py-1 text-[var(--color-primary)]" onClick={() => {
              setSmallerWindow(null)
              void host.selectModel(smallerWindow.provider, smallerWindow.model)
            }}>{strings.contextSwitchModel}</button>
            <button type="button" className="py-1" onClick={() => setSmallerWindow(null)}>{strings.commonCancel}</button>
          </div>
        </div>
      )}
      {/* Type-ahead queue */}
      {!draftOnly && queued.length > 0 && (
        <div className="mx-auto mb-1.5 flex flex-col gap-1" style={{ padding: '0 8px 6px' }}>
          {queued.map((q, i) => (
            <div
              key={q.id}
              className="flex items-center gap-2 rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-muted)] px-2 py-1.5 text-xs text-[var(--color-foreground)]"
            >
              <span
                className="grid h-4 w-4 shrink-0 place-items-center rounded-[var(--radius-pill)] bg-[var(--neutral-wash)] font-mono text-[10px] font-semibold text-[var(--color-foreground)]"
              >
                {i + 1}
              </span>
              <span className="min-w-0 flex-1 truncate">{q.text}</span>
              {q.images && q.images.length > 0 && (
                <span className="inline-flex shrink-0 items-center gap-0.5 font-mono text-[11px] text-[var(--color-muted-foreground)]">
                  <PaperClipIcon className="h-3 w-3" />
                  {q.images.length}
                </span>
              )}
              <button
                type="button"
                title={strings.removeQueued}
                aria-label={strings.removeQueued}
                onClick={() => actions.removeQueuedMessage(q.id)}
                className="grid h-5 w-5 shrink-0 place-items-center rounded-[var(--radius-md)] border-none bg-transparent text-[var(--color-muted-foreground)] transition-colors hover:bg-[var(--color-secondary)] hover:text-[var(--color-foreground)]"
              >
                <XMarkIcon className="h-3 w-3" />
              </button>
            </div>
          ))}
        </div>
      )}

      <div
        className={`relative mx-auto flex flex-col ${
          isElevated
            ? 'rounded-[var(--radius-2xl)] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-xl)]'
            : 'z-[2] rounded-[var(--radius-2xl)] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-sm)]'
        }`}
        style={{ padding: isElevated ? '6px 12px 12px' : '14px 16px 10px' }}
      >
        {/* Slash command menu */}
        {!draftOnly && showSlashMenu && filteredSlashCommands.length > 0 && (
          <div className="absolute bottom-full left-0 right-0 z-30 mb-2 max-h-[200px] overflow-y-auto rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface)] py-1.5 shadow-[var(--shadow-md)]">
            {filteredSlashCommands.map((cmd, i) => (
              <button
                key={cmd.slash}
                type="button"
                onMouseEnter={() => setSelectedSlashIdx(i)}
                onClick={() => applySlashCommand(cmd)}
                className={`flex w-full items-start gap-2.5 px-3.5 py-2 text-left transition-colors ${
                  i === selectedSlashIdx ? 'bg-[var(--color-muted)]' : ''
                }`}
              >
                <span className="shrink-0 font-mono text-xs text-[var(--color-primary)]">{cmd.slash}</span>
                {cmd.type === 'flow' && (
                  <span className="shrink-0 rounded-[var(--radius-pill)] border border-[var(--accent-wash)] bg-[var(--accent-wash)] px-1.5 py-0.5 text-[10px] font-semibold leading-none text-[var(--color-primary)]">
                    {strings.workflowBadge}
                  </span>
                )}
                <span className="truncate text-[11px] text-[var(--color-muted-foreground)]">{cmd.description}</span>
              </button>
            ))}
          </div>
        )}

        {!draftOnly && !hasMessages && (
          <div
            className="flex min-w-0 items-center gap-1.5"
            style={{ padding: isElevated ? '2px 4px 9px' : '0 2px 5px' }}
          >
            {contextHeader ?? (
              <>
                <WorkspacePicker host={host} placement={pickerPlacement} />
                <BranchPicker host={host} placement={pickerPlacement} />
              </>
            )}
          </div>
        )}

        <div
          className={`transition-colors ${
            isElevated
              ? 'rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[color-mix(in_srgb,var(--color-surface)_90%,#000)]'
              : 'rounded-[var(--radius-lg)]'
          }`}
          style={isElevated ? { padding: '14px 16px 0' } : undefined}
        >
          {/* Textarea + image previews */}
          <div className="pb-2">
            <textarea
              ref={textareaRef}
              value={input}
              rows={1}
              onChange={handleInput}
              onKeyDown={handleKeyDown}
              onSelect={handleSelect}
              onPaste={handlePaste}
              disabled={isUploadingFiles}
              aria-label={strings.placeholder}
              placeholder={
                isRunning
                  ? strings.queuePlaceholder
                    : goalArmed
                    ? strings.goalPlaceholder
                    : strings.placeholder
              }
              className="block w-full resize-none border-none bg-transparent text-sm leading-relaxed text-[var(--color-foreground)] outline-none focus-visible:outline-none"
              style={{ minHeight: isElevated ? 56 : 36, maxHeight: 200, fontFamily: 'var(--font-sans)' }}
            />

            {pendingImages.length > 0 && (
              <div className="mt-2">
                <AttachmentList images={pendingImages} onRemove={removeImage} size={56} />
              </div>
            )}

            {pendingFileItems.length > 0 && (
              <div className="mt-2">
                <PendingAttachmentList items={pendingFileItems} size={56} />
              </div>
            )}

            <input
              ref={fileInputRef}
              aria-label={strings.attachFiles}
              type="file"
              multiple
              onChange={handleFileSelect}
              disabled={draftOnly || isUploadingFiles}
              className="hidden"
            />
          </div>

          {/* Toolbar */}
          <div
            className="jcode-product-composer-toolbar flex items-center justify-between gap-2 py-2"
            style={{ paddingBottom: 12 }}
          >
            {/* Toolbar-left: + menu, mode picker, goal chip */}
            {draft ? draft.notice : <div className="jcode-product-composer-toolbar-left flex min-w-0 items-center gap-1.5">
              {/* + menu */}
              <div className="relative">
                <button
                  type="button"
                  title={strings.add}
                  aria-haspopup="menu"
                  onClick={(e: ReactMouseEvent) => { e.stopPropagation(); openAdd() }}
                  className={`grid h-[30px] w-[30px] place-items-center rounded-[var(--radius-md)] border-none bg-transparent text-[var(--color-muted-foreground)] transition-colors hover:bg-[var(--color-secondary)] hover:text-[var(--color-foreground)] ${
                    showAddMenu ? 'bg-[var(--color-secondary)] text-[var(--color-foreground)]' : ''
                  }`}
                >
                  <PlusIcon className="h-4 w-4" />
                </button>
                {showAddMenu && (
                  <div
                    ref={addPopup.ref}
                    style={addPopup.style}
                    role="menu"
                    aria-label={strings.add}
                    onKeyDown={handleAddMenuKeyDown}
                    className="jcode-product-composer-add-menu absolute bottom-full left-0 z-20 mb-1 min-w-[188px] rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface)] py-1 shadow-[var(--shadow-md)]"
                  >
                    <div className="px-3 pb-1 pt-1 text-[10px] font-semibold uppercase tracking-[0.08em] text-[var(--color-muted-foreground)]">
                      {strings.add}
                    </div>
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => { triggerFileUpload(); setShowAddMenu(false) }}
                      className="flex w-full items-center gap-2.5 px-3 py-1.5 text-left text-xs text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]"
                    >
                      <PaperClipIcon className="h-3.5 w-3.5 shrink-0 text-[var(--color-muted-foreground)]" />
                      <span>{strings.attachFiles}</span>
                      {pendingImages.length + pendingFiles.length > 0 && (
                        <span className="ml-auto font-mono text-[10px] text-[var(--color-primary)]">{pendingImages.length + pendingFiles.length}</span>
                      )}
                    </button>
                    {host.historyPicker && (
                      <button type="button" role="menuitem" onClick={() => { setShowAddMenu(false); host.historyPicker?.open() }}
                        className="flex w-full items-center gap-2.5 px-3 py-1.5 text-left text-xs text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]">
                        <ClockIcon className="h-3.5 w-3.5 shrink-0 text-[var(--color-muted-foreground)]" />
                        <span>{host.historyPicker.label}</span>
                      </button>
                    )}
                    {hasMessages && host.worktreePicker && (
                      <button type="button" role="menuitem" onClick={() => { setShowAddMenu(false); host.worktreePicker?.open() }}
                        className="flex w-full items-center gap-2.5 px-3 py-1.5 text-left text-xs text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]">
                        <FolderPlusIcon className="h-3.5 w-3.5 shrink-0 text-[var(--color-muted-foreground)]" />
                        <span>{host.worktreePicker.label}</span>
                      </button>
                    )}
                    <div className="mx-2 my-1 h-px bg-[var(--color-border)]" aria-hidden="true" />
                    <button
                      type="button"
                      role="menuitem"
                      onClick={() => insertToken('/')}
                      className="flex w-full items-center gap-2.5 px-3 py-1.5 text-left text-xs text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]"
                    >
                      <span className="w-[15px] shrink-0 text-center font-mono text-sm leading-none text-[var(--color-muted-foreground)]">/</span>
                      <span>{strings.command}</span>
                    </button>
                    <button
                      type="button"
                      role="menuitemcheckbox"
                      aria-checked={goalArmed}
                      title={goalArmed ? strings.goalHintNextReplaces : strings.goalHintNext}
                      onClick={() => { host.setGoalArmed(!goalArmed); setShowAddMenu(false) }}
                      className={`flex w-full items-center gap-2.5 px-3 py-1.5 text-left text-xs text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)] ${
                        goalArmed ? 'bg-[var(--neutral-wash)] text-[var(--color-foreground)]' : ''
                      }`}
                    >
                      <ViewfinderCircleIcon className={`h-3.5 w-3.5 shrink-0 ${goalArmed ? 'text-[var(--color-primary)]' : 'text-[var(--color-muted-foreground)]'}`} />
                      <span>{strings.goal}</span>
                    </button>
                  </div>
                )}
              </div>

              {/* Mode picker */}
              {modeSelection && <div className="jcode-product-composer-picker-anchor jcode-product-composer-mode-picker relative">
                <button
                  type="button"
                  aria-expanded={showModePicker}
                  aria-label={modeLabel(strings, mode)}
                  title={modeRestricted ? strings.modeCeilingHint : modeLabel(strings, mode)}
                  onClick={(e: ReactMouseEvent) => { e.stopPropagation(); openMode() }}
                  className="jcode-product-composer-picker-trigger inline-flex h-7 items-center gap-[7px] rounded-[var(--radius-lg)] border border-transparent bg-transparent px-2 text-xs font-medium text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]"
                >
                  <span className="grid h-[18px] w-[18px] shrink-0 place-items-center text-[var(--color-primary)]">
                    <currentModeDef.Icon className="h-3.5 w-3.5" />
                  </span>
                  <span
                    className={`jcode-product-composer-picker-label ${
                      mode === 'full_access'
                        ? 'text-[color-mix(in_srgb,var(--color-error-fg)_72%,var(--color-background))]'
                        : mode === 'auto'
                          ? 'text-[var(--color-primary)]'
                          : mode === 'plan'
                            ? 'text-[var(--color-success)]'
                            : ''
                    }`}
                  >
                    {modeLabel(strings, mode)}
                  </span>
                  <ChevronDownIcon
                    className={`jcode-product-composer-picker-chevron h-3 w-3 opacity-55 transition-transform ${showModePicker ? 'rotate-180' : ''}`}
                  />
                </button>
                {showModePicker && (
                  <div ref={modePopup.ref} style={modePopup.style} className="jcode-product-composer-mode-menu absolute bottom-full left-0 z-[var(--z-dropdown)] mb-1 w-[264px] rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] p-1 shadow-[var(--shadow-lg)]">
                    {modeDefs.map((m) => {
                      const active = mode === m.value
                      return (
                        <button
                          key={m.value}
                          type="button"
                          onClick={() => selectMode(m.value)}
                          className={`flex w-full items-start gap-2.5 rounded-[var(--radius-md)] border-none bg-transparent px-2 py-2 text-left text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)] ${
                            active ? 'bg-[var(--neutral-wash)]' : ''
                          }`}
                        >
                          <span
                            className={`mt-px grid h-[26px] w-[26px] shrink-0 place-items-center ${
                              m.risk === 'danger'
                                ? 'text-[color-mix(in_srgb,var(--color-error-fg)_72%,var(--color-background))]'
                                : m.risk === 'plan'
                                  ? 'text-[var(--color-success)]'
                                  : 'text-[var(--color-primary)]'
                            }`}
                          >
                            <m.Icon className="h-4 w-4" />
                          </span>
                          <span className="min-w-0 flex-1 pt-px">
                            <span
                              className={`block text-[12.5px] font-medium ${
                                active ? 'font-semibold' : ''
                              } ${
                                m.risk === 'danger'
                                  ? 'text-[color-mix(in_srgb,var(--color-error-fg)_72%,var(--color-background))]'
                                  : m.risk === 'info'
                                    ? 'text-[var(--color-primary)]'
                                    : m.risk === 'plan'
                                      ? 'text-[var(--color-success)]'
                                      : 'text-[var(--color-foreground)]'
                              }`}
                            >
                              {strings[m.labelKey]}
                            </span>
                            <span className="mt-px block text-[10.5px] leading-[1.4] text-[var(--color-muted-foreground)]">
                              {strings[m.subKey]}
                            </span>
                          </span>
                          {active && <CheckIcon className="mt-[3px] h-3.5 w-3.5 shrink-0 text-[var(--color-primary)]" />}
                        </button>
                      )
                    })}
                    {modeRestricted && (
                      <div className="border-t border-[var(--color-border)] px-2.5 pb-1.5 pt-2 text-[10.5px] leading-[1.4] text-[var(--color-muted-foreground)]">
                        {strings.modeCeilingHint}
                      </div>
                    )}
                  </div>
                )}
              </div>}

              {/* Goal chip (armed) */}
              {goalArmed && (
                <>
                  <span aria-hidden="true" className="mx-0.5 h-4 w-px shrink-0 bg-[var(--color-border)]" />
                  <div
                    title={strings.goalHintNextReplaces}
                    className="inline-flex h-[26px] items-center gap-1.5 rounded-[var(--radius-md)] bg-[var(--neutral-wash)] px-2 text-xs font-medium text-[var(--color-primary)]"
                    style={{ paddingLeft: 4, paddingRight: 9 }}
                  >
                    <button
                      type="button"
                      title={strings.goalHintRemove}
                      onClick={() => host.setGoalArmed(false)}
                      className="grid h-4 w-4 place-items-center rounded-[var(--radius-pill)] border-none bg-[color-mix(in_srgb,var(--color-primary)_18%,transparent)] text-[var(--color-primary)] transition-colors hover:bg-[color-mix(in_srgb,var(--color-primary)_34%,transparent)]"
                    >
                      <XMarkIcon className="h-2.5 w-2.5" />
                    </button>
                    <ViewfinderCircleIcon className="h-3 w-3" />
                    <span>{strings.goal}</span>
                  </div>
                </>
              )}

            </div>}

            {/* Toolbar-right: token ring, model picker, effort picker, stop/send */}
            <div className="jcode-product-composer-toolbar-right flex min-w-0 items-center gap-2">
              {/* Context-fill ring */}
              {!draftOnly && showContext && (
                <div className="relative">
                  <button
                    type="button"
                    title={strings.contextTitle}
                    aria-label={strings.contextTitle}
                    aria-expanded={showContextPopup}
                    onClick={(e) => { e.stopPropagation(); void toggleContextPopup() }}
                    className="inline-flex items-center gap-[5px] rounded-[var(--radius-sm)] border-none bg-transparent px-[5px] py-0.5 font-mono text-[10px] text-[var(--color-muted-foreground)] transition-colors hover:bg-[var(--color-secondary)] hover:text-[var(--color-foreground)]"
                  >
                    {!hasUsage ? <DocumentMagnifyingGlassIcon className="h-4 w-4" /> : <>
                    <svg width="17" height="17" viewBox="0 0 16 16" aria-hidden="true">
                      <circle
                        cx="8"
                        cy="8"
                        r="6.4"
                        fill="none"
                        stroke="color-mix(in srgb, var(--color-foreground) 20%, transparent)"
                        strokeWidth="2.2"
                      />
                      <circle
                        cx="8"
                        cy="8"
                        r="6.4"
                        fill="none"
                        stroke={ctxRingColor}
                        strokeWidth="2.2"
                        strokeLinecap="round"
                        strokeDasharray={ctxRingCirc}
                        strokeDashoffset={ctxRingOffset}
                        transform="rotate(-90 8 8)"
                        style={{ transition: 'stroke-dashoffset 0.3s ease' }}
                      />
                    </svg>
                    <span className="jcode-product-composer-context-label tabular-nums">{tokenPct}%</span>
                    </>}
                    {host.spending?.label && <span className="hidden tabular-nums sm:inline">{host.spending.label}</span>}
                  </button>
                  {showContextPopup && (
                    <ContextCapacityPopup
                      spending={host.spending?.details}
                      strings={strings}
                      loading={taskStatsLoading}
                      stats={taskStats}
                      total={tokenSnapshot?.total_tokens || 0}
                      limit={tokenSnapshot?.model_context_limit || currentWindow || 0}
                      prompt={tokenSnapshot?.prompt_tokens || 0}
                      completion={tokenSnapshot?.completion_tokens || 0}
                      cached={tokenSnapshot?.cached_tokens}
                      cacheWrite={tokenSnapshot?.cache_write_tokens}
                      reasoning={tokenSnapshot?.reasoning_tokens}
                    />
                  )}
                </div>
              )}

              {/* Model picker + effort picker */}
              {!draftOnly && modelSelection && <div className="jcode-product-composer-picker-anchor jcode-product-composer-model-picker relative flex items-center gap-1">
                <button
                  type="button"
                  aria-expanded={showModelPicker}
                  aria-label={modelName ? getModelDisplayName(providerName, modelName) : 'model'}
                  title={modelName ? getModelDisplayName(providerName, modelName) : 'model'}
                  onClick={(e: ReactMouseEvent) => { e.stopPropagation(); openModel() }}
                  className="jcode-product-composer-picker-trigger inline-flex h-7 items-center gap-1.5 rounded-[var(--radius-lg)] border border-transparent bg-transparent px-2 text-xs font-medium text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]"
                >
                  {providerName && <ProviderIcon provider={providerInfoFor(providerName)?.kind || providerName} custom={providerInfoFor(providerName)?.custom} size={16} resolveIcon={host.resolveProviderIcon} />}
                  {!providerName && <SquaresPlusIcon className="h-4 w-4" />}
                  <span className="jcode-product-composer-picker-label">
                    {modelName ? getModelDisplayName(providerName, modelName) : 'model'}
                  </span>
                  <ChevronDownIcon
                    className={`jcode-product-composer-picker-chevron h-3 w-3 opacity-55 transition-transform ${showModelPicker ? 'rotate-180' : ''}`}
                  />
                </button>

                {/* Effort picker */}
                {effortSelection && showEffortControl && (
                  <div className="jcode-product-composer-picker-anchor jcode-product-composer-effort-picker relative">
                    <button
                      type="button"
                      aria-expanded={showEffortPicker}
                      aria-label={`${strings.effort}: ${currentEffort || strings.effortDefault}`}
                      title={strings.effortTitle}
                      onClick={(e: ReactMouseEvent) => { e.stopPropagation(); openEffort() }}
                      className="jcode-product-composer-picker-trigger inline-flex h-7 items-center gap-1 rounded-[var(--radius-lg)] border border-transparent bg-transparent px-2 text-xs font-medium text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]"
                    >
                      <SparklesIcon className="h-3 w-3" />
                      <span className="jcode-product-composer-picker-label">{currentEffort || strings.effort}</span>
                      <ChevronDownIcon
                        className={`jcode-product-composer-picker-chevron effort-chev h-3 w-3 opacity-55 transition-transform ${showEffortPicker ? 'rotate-180' : ''}`}
                      />
                    </button>

                    {showEffortPicker && (
                      <div ref={effortPopup.ref} style={effortPopup.style} className="jcode-product-composer-effort-menu absolute bottom-full right-0 z-[var(--z-dropdown)] mb-1 flex min-w-[140px] flex-col gap-px rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface)] p-1 shadow-[var(--shadow-md)]">
                        <button
                          type="button"
                          onClick={() => pickEffort('')}
                          className={`flex w-full items-center justify-between gap-2 rounded-[var(--radius-sm)] border-none bg-transparent px-2 py-1.5 text-xs text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)] ${
                            !currentEffort ? 'font-semibold text-[var(--color-primary)]' : ''
                          }`}
                        >
                          <span>{strings.effortDefault}</span>
                          {!currentEffort && <CheckIcon className="h-3.5 w-3.5 text-[var(--color-primary)]" />}
                        </button>
                        {currentEffortOptions.map((opt) => (
                          <button
                            key={opt}
                            type="button"
                            onClick={() => pickEffort(opt)}
                            className={`flex w-full items-center justify-between gap-2 rounded-[var(--radius-sm)] border-none bg-transparent px-2 py-1.5 text-xs text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)] ${
                              currentEffort === opt ? 'font-semibold text-[var(--color-primary)]' : ''
                            }`}
                          >
                            <span className="font-mono">{opt}</span>
                            {currentEffort === opt && <CheckIcon className="h-3.5 w-3.5 text-[var(--color-primary)]" />}
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                )}

                {/* Custom agent picker — absent when no Markdown agents exist. */}
                {agents.length > 0 && (
                  <div className="jcode-product-composer-picker-anchor jcode-product-composer-agent-picker relative">
                    <button
                      type="button"
                      aria-expanded={showAgentPicker}
                      aria-label={`${strings.agentTitle}: ${agentName || strings.agentDefault}`}
                      title={agentName || strings.agentDefault}
                      onClick={(e: ReactMouseEvent) => { e.stopPropagation(); openAgent() }}
                      className="jcode-product-composer-picker-trigger inline-flex h-7 max-w-[180px] items-center gap-1.5 rounded-[var(--radius-lg)] border border-transparent bg-transparent px-2 text-xs font-medium text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]"
                    >
                      <CpuChipIcon className="h-3.5 w-3.5 shrink-0" />
                      <span className="jcode-product-composer-picker-label truncate">
                        {agentName || strings.agentDefault}
                      </span>
                      <ChevronDownIcon
                        className={`jcode-product-composer-picker-chevron h-3 w-3 shrink-0 opacity-55 transition-transform ${showAgentPicker ? 'rotate-180' : ''}`}
                      />
                    </button>

                    {showAgentPicker && (
                      <div
                        ref={agentPopup.ref}
                        style={agentPopup.style}
                        className="jcode-product-composer-agent-menu absolute bottom-full right-0 z-[var(--z-dropdown)] mb-1 w-[min(300px,calc(100vw-32px))] rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] p-1 shadow-[var(--shadow-lg)]"
                      >
                        <button
                          type="button"
                          onClick={() => selectAgent('')}
                          className={`flex w-full items-start gap-2.5 rounded-[var(--radius-md)] border-none bg-transparent px-2.5 py-2 text-left transition-colors hover:bg-[var(--color-muted)] ${
                            !agentName ? 'bg-[var(--neutral-wash)]' : ''
                          }`}
                        >
                          <CpuChipIcon className="mt-0.5 h-4 w-4 shrink-0 text-[var(--color-muted-foreground)]" />
                          <span className="min-w-0 flex-1">
                            <span className="block text-[12.5px] font-medium text-[var(--color-foreground)]">
                              {strings.agentDefault}
                            </span>
                            <span className="mt-0.5 block text-[10.5px] leading-[1.4] text-[var(--color-muted-foreground)]">
                              {strings.agentDefaultSub}
                            </span>
                          </span>
                          {!agentName && <CheckIcon className="mt-1 h-3.5 w-3.5 shrink-0 text-[var(--color-primary)]" />}
                        </button>
                        <div className="my-1 h-px bg-[var(--color-border)]" />
                        {agents.map((customAgent) => {
                          const active = agentName === customAgent.name
                          return (
                            <button
                              key={customAgent.name}
                              type="button"
                              onClick={() => selectAgent(customAgent.name)}
                              className={`flex w-full items-start gap-2.5 rounded-[var(--radius-md)] border-none bg-transparent px-2.5 py-2 text-left transition-colors hover:bg-[var(--color-muted)] ${
                                active ? 'bg-[var(--neutral-wash)]' : ''
                              }`}
                            >
                              <CpuChipIcon className="mt-0.5 h-4 w-4 shrink-0 text-[var(--color-muted-foreground)]" />
                              <span className="min-w-0 flex-1">
                                <span className="block truncate text-[12.5px] font-medium text-[var(--color-foreground)]">
                                  {customAgent.name}
                                </span>
                                <span className="mt-0.5 line-clamp-2 block text-[10.5px] leading-[1.4] text-[var(--color-muted-foreground)]">
                                  {customAgent.description}
                                </span>
                                {customAgent.model && (
                                  <span className="mt-1 inline-flex rounded-[var(--radius-pill)] bg-[var(--color-muted)] px-1.5 py-0.5 font-mono text-[9px] tracking-[0.04em] text-[var(--color-muted-foreground)]">
                                    {customAgent.model}
                                  </span>
                                )}
                              </span>
                              {active && <CheckIcon className="mt-1 h-3.5 w-3.5 shrink-0 text-[var(--color-primary)]" />}
                            </button>
                          )
                        })}
                      </div>
                    )}
                  </div>
                )}

                {/* Model picker panel */}
                {showModelPicker && (
                  <div ref={modelPopup.ref} style={modelPopup.style} className="jcode-product-composer-model-menu absolute bottom-full right-0 z-[var(--z-dropdown)] mb-1 flex w-[min(290px,calc(100vw-32px))] flex-col overflow-hidden rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-lg)]">
                    {/* Search */}
                    <div className="flex items-center gap-2 border-b border-[var(--color-border)] px-3 py-2 text-[var(--color-foreground)]">
                      <MagnifyingGlassIcon className="h-3.5 w-3.5" />
                      <input
                        value={modelFilter}
                        onChange={(e) => setModelFilter(e.target.value)}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter') {
                            e.preventDefault()
                            selectFirstFiltered()
                          }
                        }}
                        placeholder={strings.modelFilter}
                        className="flex-1 border-none bg-transparent text-[13px] text-[var(--color-foreground)] outline-none"
                      />
                      <kbd className="rounded-[var(--radius-sm)] border border-[var(--color-border)] bg-[var(--color-muted)] px-[5px] py-px font-mono text-[10px] text-[var(--color-muted-foreground)]">/</kbd>
                    </div>

                    {/* Pinned current row */}
                    {providerName && modelName && (
                      <div className="flex items-center gap-2.5 border-b border-[var(--color-border)] px-3 py-2">
                        <CheckCircleIcon className="h-[17px] w-[17px] shrink-0 text-[var(--color-primary)]" title={strings.modelCurrent} />
                        <ProviderIcon provider={providerInfoFor(providerName)?.kind || providerName} custom={providerInfoFor(providerName)?.custom} size={22} resolveIcon={host.resolveProviderIcon} />
                        <span className="flex min-w-0 flex-1 flex-col">
                          <span className="truncate text-[12.5px] text-[var(--color-foreground)]">{getModelDisplayName(providerName, modelName)}</span>
                          <span className="mt-px truncate font-mono text-[10px] text-[var(--color-muted-foreground)]">{modelSubline(modelName, currentModelInfo)}</span>
                        </span>
                        <span className="inline-flex shrink-0 items-center gap-1.5">
                          {currentModelInfo?.reasoning && <SparklesIcon className="h-[15px] w-[15px]" title={strings.modelReasoning} strokeWidth={1.9} />}
                          {currentModelInfo?.tool_call && <WrenchScrewdriverIcon className="h-[15px] w-[15px]" title={strings.modelTools} strokeWidth={1.9} />}
                          {acceptsImageInput(currentModelInfo) && <PhotoIcon className="h-[15px] w-[15px]" title={strings.modelImages} strokeWidth={1.9} />}
                          {generatesImages(currentModelInfo) && <SquaresPlusIcon className="h-[15px] w-[15px]" title={strings.modelImageOutput} strokeWidth={1.9} />}
                        </span>
                      </div>
                    )}

                    {/* List */}
                    <div className="jcode-product-composer-model-list flex-1 overflow-y-auto p-1">
                      {/* Favorites */}
                      {favoriteModelRefs.length > 0 && (
                        <>
                          <div className="flex items-center gap-2 px-2 pb-1 pt-2 text-[10px] font-semibold uppercase tracking-[0.06em] text-[var(--color-muted-foreground)]">
                            {strings.modelFavorites}
                            <span className="font-mono font-normal normal-case tracking-normal opacity-70">{favoriteModelRefs.length}</span>
                          </div>
                          {favoriteModelRefs.map((r) => {
                            const info = modelInfoFor(r.provider, r.model)
                            return (
                              <button
                                key={`fav-${r.provider}-${r.model}`}
                                type="button"
                                onClick={() => selectModel(r.provider, r.model)}
                                className="group flex w-full items-center gap-2.5 rounded-[var(--radius-md)] border-none bg-transparent px-2 py-1.5 text-left transition-colors hover:bg-[var(--color-muted)]"
                              >
                                <ProviderIcon provider={providerInfoFor(r.provider)?.kind || r.provider} custom={providerInfoFor(r.provider)?.custom} size={22} resolveIcon={host.resolveProviderIcon} />
                                <span className="flex min-w-0 flex-1 flex-col">
                                  <span className="truncate text-[12.5px] text-[var(--color-foreground)]">{getModelDisplayName(r.provider, r.model)}</span>
                                  <span className="mt-px truncate font-mono text-[10px] text-[var(--color-muted-foreground)]">{modelSubline(r.model, info)}</span>
                                </span>
                                <span className="inline-flex shrink-0 items-center gap-1.5">
                                  {info?.reasoning && <SparklesIcon className="h-[15px] w-[15px]" title={strings.modelReasoning} strokeWidth={1.9} />}
                                  {info?.tool_call && <WrenchScrewdriverIcon className="h-[15px] w-[15px]" title={strings.modelTools} strokeWidth={1.9} />}
                                  {acceptsImageInput(info) && <PhotoIcon className="h-[15px] w-[15px]" title={strings.modelImages} strokeWidth={1.9} />}
                                  {generatesImages(info) && <SquaresPlusIcon className="h-[15px] w-[15px]" title={strings.modelImageOutput} strokeWidth={1.9} />}
                                </span>
                                {modelFavorites && (
                                  <StarIconSolid
                                    data-model-favorite
                                    className="h-3.5 w-3.5 shrink-0 text-[var(--color-primary)]"
                                    onClick={(e: ReactMouseEvent) => { e.stopPropagation(); void host.toggleFavorite(r.provider, r.model) }}
                                  />
                                )}
                              </button>
                            )
                          })}
                        </>
                      )}

                      {/* All providers */}
                      {pickerProviders.map((p) => (
                        <div key={p.id}>
                          <div className="flex items-center gap-2 px-2 pb-1 pt-2 text-[10px] font-semibold uppercase tracking-[0.06em] text-[var(--color-muted-foreground)]">
                            {p.name}
                            {p.source === 'cloud' && (
                              <span className="rounded-full border border-[var(--color-border)] bg-[var(--neutral-wash)] px-1.5 py-px text-[9px] font-semibold normal-case tracking-normal text-[var(--color-foreground)]">
                                Cloud{p.scope_name ? ` · ${p.scope_name}` : ''}
                              </span>
                            )}
                          </div>
                          {p.models.map((m) => {
                            const active = providerName === p.id && modelName === m.id
                            const isFav = favoriteModels.includes(`${p.id}/${m.id}`)
                            return (
                              <div
                                key={`${p.id}-${m.id}`}
                                role="button"
                                tabIndex={0}
                                onClick={() => selectModel(p.id, m.id)}
                                onKeyDown={(e) => {
                                  if (e.key === 'Enter' || e.key === ' ') {
                                    e.preventDefault()
                                    void selectModel(p.id, m.id)
                                  }
                                }}
                                className={`group flex w-full cursor-pointer items-center gap-2.5 rounded-[var(--radius-md)] border-none bg-transparent px-2 py-1.5 text-left transition-colors hover:bg-[var(--color-muted)] ${
                                  active ? 'bg-[var(--neutral-wash)]' : ''
                                }`}
                              >
                                <ProviderIcon provider={p.kind || p.id} custom={p.custom} size={22} resolveIcon={host.resolveProviderIcon} />
                                <span className="flex min-w-0 flex-1 flex-col">
                                  <span className={`truncate text-[12.5px] leading-snug text-[var(--color-foreground)] ${active ? 'font-semibold text-[var(--color-primary)]' : ''}`}>{m.name || m.id}</span>
                                  <span className="mt-px truncate font-mono text-[10px] text-[var(--color-muted-foreground)]">{modelSubline(m.id, m)}</span>
                                </span>
                                {m.recommended && (
                                  <span className="shrink-0 rounded-[var(--radius-xs)] border border-[var(--color-border)] bg-[var(--neutral-wash-strong)] px-1.5 py-px text-[10px] font-semibold text-[var(--color-foreground)]">{strings.commonRecommended}</span>
                                )}
                                <span className="inline-flex shrink-0 items-center gap-1.5">
                                  {m.reasoning && <SparklesIcon className="h-[15px] w-[15px]" title={strings.modelReasoning} strokeWidth={1.9} />}
                                  {m.tool_call && <WrenchScrewdriverIcon className="h-[15px] w-[15px]" title={strings.modelTools} strokeWidth={1.9} />}
                                  {acceptsImageInput(m) && <PhotoIcon className="h-[15px] w-[15px]" title={strings.modelImages} strokeWidth={1.9} />}
                                  {generatesImages(m) && <SquaresPlusIcon className="h-[15px] w-[15px]" title={strings.modelImageOutput} strokeWidth={1.9} />}
                                  {m.input_modalities && !acceptsImageInput(m) && <PhotoIcon className="h-[15px] w-[15px] text-[var(--color-warning-fg)]" title={strings.modelNoImageInput} strokeWidth={1.9} />}
                                </span>
                                {active && <CheckIcon className="h-3.5 w-3.5 shrink-0 text-[var(--color-primary)]" strokeWidth={2} />}
                                {modelFavorites && (
                                  <StarIcon
                                    data-model-favorite
                                    className={`h-3.5 w-3.5 shrink-0 cursor-pointer border-none bg-transparent transition-opacity hover:text-[var(--color-primary)] ${
                                      isFav ? 'text-[var(--color-primary)] opacity-100' : 'text-[var(--color-muted-foreground)] opacity-0 group-hover:opacity-100'
                                    }`}
                                    onClick={(e: ReactMouseEvent) => { e.stopPropagation(); void host.toggleFavorite(p.id, m.id) }}
                                  />
                                )}
                              </div>
                            )
                          })}
                        </div>
                      ))}

                      {pickerProviders.length === 0 && (
                        <div className="px-2 py-5 text-center text-[13px] text-[var(--color-muted-foreground)]">
                          {modelFilter ? strings.modelNoMatch : strings.modelNone}
                        </div>
                      )}
                    </div>

                    {host.modelProfile && (
                      <div className="border-t border-[var(--color-border)] px-1.5 pt-1.5">
                        <button type="button"
                          onClick={(e: ReactMouseEvent) => { e.stopPropagation(); setShowModelPicker(false); host.modelProfile?.open(selectModel) }}
                          className="flex w-full items-center gap-2 rounded-[var(--radius-md)] border-none bg-transparent px-2 py-1.5 text-left text-xs text-[var(--color-foreground)] hover:bg-[var(--color-muted)]">
                          <WrenchScrewdriverIcon className="h-3.5 w-3.5" />
                          {host.modelProfile.label}
                        </button>
                      </div>
                    )}
                    {/* Footer → Manage models */}
                    {modelManagement && <div className="border-t border-[var(--color-border)] p-1.5">
                      <button
                        type="button"
                        onClick={(e: ReactMouseEvent) => { e.stopPropagation(); setShowModelPicker(false); setShowManageModels(true) }}
                        className="flex w-full items-center gap-2 rounded-[var(--radius-md)] border-none bg-transparent px-2 py-1.5 text-left text-xs text-[var(--color-foreground)] transition-colors hover:bg-[var(--color-muted)]"
                      >
                        <SquaresPlusIcon className="h-3.5 w-3.5" />
                        {strings.modelManage}
                      </button>
                    </div>}
                  </div>
                )}
              </div>}

              {/* Stop button */}
              {!draftOnly && isRunning && (
                <button
                  type="button"
                  title={host.delivery?.hasNext || queued.length > 0 ? strings.stopAndNext : strings.stopAgent}
                  onClick={() => actions.stop()}
                  className="flex shrink-0 items-center gap-[5px] whitespace-nowrap rounded-[var(--radius-lg)] border-none bg-[var(--color-destructive)] px-3 py-[5px] text-xs font-medium text-[var(--color-on-destructive)]"
                >
                  <StopIcon className="h-3.5 w-3.5" />
                  <span className="jcode-product-composer-action-label">{strings.stop}</span>
                </button>
              )}

              {/* Send button */}
              {showSend && (
                <button
                  type="button"
                  disabled={!canSend}
                  aria-label={isRunning ? strings.queue : strings.send}
                  onClick={() => void send()}
                  className="flex shrink-0 items-center gap-[5px] whitespace-nowrap rounded-[var(--radius-lg)] border-none bg-[var(--color-primary)] px-3 py-[5px] text-xs font-medium text-[var(--color-on-primary)] transition-[opacity,transform] disabled:cursor-not-allowed disabled:opacity-45 enabled:hover:opacity-90"
                >
                  <PaperAirplaneIcon className="h-3.5 w-3.5" />
                  <span className="jcode-product-composer-action-label">
                    {isRunning ? strings.queue : strings.send}
                  </span>
                </button>
              )}
            </div>
          </div>
        </div>
      </div>

      {/* Manage Models dialog (portal to body) */}
      {!draftOnly && modelManagement && showManageModels && createPortal(
        <ManageModelsDialog
          strings={strings}
          resolveIcon={host.resolveProviderIcon}
          providers={filteredProviders}
          filter={modelFilter}
          onFilter={setModelFilter}
          visibleCount={manageVisibleCount}
          totalCount={manageTotalCount}
          onClose={async () => {
            setShowManageModels(false)
            setModelFilter('')
            // Re-hydrate the catalog.
            await host.refreshModels()
          }}
          onToggle={(provider, model, enabled) => host.setModelEnabled(provider, model, enabled)}
        />,
        document.body,
      )}
    </div>
  )
}

// ─── Context capacity popup ─────────────────────────────────────────────────

function ContextCapacityPopup({
  spending,
  strings,
  loading,
  stats,
  total,
  limit,
  prompt,
  completion,
  cached,
  cacheWrite,
  reasoning,
}: {
  strings: ProductComposerStrings
  loading: boolean
  stats: TaskStats | null
  spending?: ReactNode
  total: number
  limit: number
  prompt: number
  completion: number
  cached?: number
  cacheWrite?: number
  reasoning?: number
}) {
  const popup = useViewportPopup(true)
  const [source, setSource] = useState(1)
  const checkpoint = stats?.checkpoint
  const context = stats?.context
  const effectiveLimit = context?.context_limit || limit
  const rows = context
    ? [
        { label: strings.contextSystemPrompt, value: context.system_prompt_tokens },
        { label: strings.contextSystemTools, value: context.system_tools_tokens },
        { label: strings.contextMcpTools, value: context.mcp_tools_tokens },
        { label: strings.contextSkills, value: context.skills_tokens },
        { label: strings.contextMessages, value: context.messages_tokens },
      ]
    : [
        { label: strings.contextInput, value: prompt },
        { label: strings.contextOutput, value: completion },
        { label: strings.contextCached, value: cached || 0 },
        ...(cacheWrite ? [{ label: strings.contextCacheWrite, value: cacheWrite }] : []),
        { label: strings.contextReasoning, value: reasoning || 0 },
      ]
  const max = Math.max(1, ...rows.map((r) => r.value))
  const percent = effectiveLimit > 0 ? Math.min(100, Math.round((total / effectiveLimit) * 100)) : 0

  return (
    <div ref={popup.ref} style={popup.style} className="absolute bottom-full right-0 z-[var(--z-dropdown)] mb-2 max-h-[60vh] w-[280px] max-w-[90vw] overflow-y-auto rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] p-3 shadow-[var(--shadow-lg)]">
      <div className="mb-2 flex items-center justify-between gap-2">
        <div>
          <div className="text-[12px] font-semibold text-[var(--color-foreground)]">{strings.contextTitle}</div>
          <div className="mt-0.5 font-mono text-[10.5px] text-[var(--color-muted-foreground)]">
            {strings.commonTokens(`${total ? formatCompact(total) : "—"} / ${effectiveLimit > 0 ? formatCompact(effectiveLimit) : '-'}`)}
          </div>
        </div>
        <span className={`font-mono text-[13px] font-semibold ${percent >= 90 ? 'text-[var(--color-destructive)]' : 'text-[var(--color-primary)]'}`}>
          {total ? percent + "%" : "—"}
        </span>
      </div>
      <div className="mb-2 h-1.5 overflow-hidden rounded-full bg-[var(--color-muted)]">
        <div className="h-full rounded-full bg-[var(--color-primary)]" style={{ width: `${percent}%` }} />
      </div>
      {loading ? (
        <div className="py-4 text-center text-xs text-[var(--color-muted-foreground)]">{strings.commonLoading}</div>
      ) : (
        <div className="space-y-1.5">
          {rows.map((row) => (
            <div key={row.label}>
              <div className="mb-0.5 flex items-center justify-between gap-2 text-[10.5px]">
                <span className="text-[var(--color-muted-foreground)]">{row.label}</span>
                <span className="font-mono text-[var(--color-foreground)]">{formatCompact(row.value)}</span>
              </div>
              <div className="h-1 overflow-hidden rounded-full bg-[var(--color-muted)]">
                <div className="h-full rounded-full bg-[var(--accent-fill)]" style={{ width: `${Math.max(2, (row.value / max) * 100)}%` }} />
              </div>
            </div>
          ))}
        </div>
      )}
      {spending}
      {!loading && checkpoint && (
        <div className="mt-2 space-y-1 border-t border-[var(--color-border)] pt-2 text-[11px] text-[var(--color-foreground)]">
          <div>{strings.contextCheckpoint} {checkpoint.through}</div>
          <div className="font-mono text-[var(--color-muted-foreground)]">
            {strings.commonTokens(checkpoint.before.toLocaleString() + ' → ' + checkpoint.after.toLocaleString())}
          </div>
          <div>{strings.contextRetained} · {checkpoint.preserved.join(', ')}</div>
          {!!checkpoint.pending?.length && (
            <details><summary className="cursor-pointer">{strings.contextPending} ({checkpoint.pending.length})</summary>
              <ul>{checkpoint.pending.map((task, i) => <li key={i}>{task}</li>)}</ul>
            </details>
          )}
          {!!checkpoint.inputs?.length && (
            <details>
              <summary className="cursor-pointer text-[var(--color-primary)]">{strings.contextSource}</summary>
              <select aria-label={strings.contextSource} value={source} onChange={event => setSource(Number(event.target.value))}
                className="my-1 w-full rounded-[var(--radius-sm)] bg-[var(--color-muted)] p-1">
                {checkpoint.inputs.slice(0, checkpoint.through).map((text, i) =>
                  <option value={i + 1} key={i}>{i + 1} · {Array.from(text.slice(0, 100)).slice(0, 28).join('')}</option>)}
              </select>
              <div className="max-h-36 overflow-auto whitespace-pre-wrap break-words">{checkpoint.inputs[source - 1]}</div>
            </details>
          )}
        </div>
      )}
      {stats?.cache_supported && (
        <div className="mt-2 rounded-[var(--radius-md)] bg-[var(--color-muted)] px-2 py-1.5 text-[10.5px] text-[var(--color-muted-foreground)]">
          {strings.contextCacheHitRate}: <span className="font-mono text-[var(--color-foreground)]">{Math.round(stats.cache_hit_rate * 100)}%</span>
          {(stats.tokens?.cache_write_tokens ?? 0) > 0 && (
            <>
              {' · '}{strings.contextCacheWrite}: <span className="font-mono text-[var(--color-foreground)]">{formatCompact(stats.tokens.cache_write_tokens ?? 0)}</span>
            </>
          )}
        </div>
      )}
    </div>
  )
}

function formatCompact(n: number): string {
  if (!Number.isFinite(n)) return '0'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n >= 10_000_000 ? 0 : 1)}M`
  if (n >= 1000) return `${Math.round(n / 1000)}K`
  return String(n)
}

// ─── Manage Models dialog ────────────────────────────────────────────────────

interface ManageModelsDialogProps {
  strings: ProductComposerStrings
  resolveIcon?: (provider: string, custom?: boolean) => string | null
  providers: ProviderInfo[]
  filter: string
  onFilter: (v: string) => void
  visibleCount: number
  totalCount: number
  onClose: () => void
  onToggle: (provider: string, model: string, enabled: boolean) => void
}

function ManageModelsDialog({
  strings,
  resolveIcon,
  providers,
  filter,
  onFilter,
  visibleCount,
  totalCount,
  onClose,
  onToggle,
}: ManageModelsDialogProps) {
  return (
    <div
      className="fixed inset-0 z-[var(--z-modal)] flex items-center justify-center bg-[var(--backdrop)]"
      style={{ backdropFilter: 'blur(6px)', WebkitBackdropFilter: 'blur(6px)' }}
      onClick={onClose}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-label={strings.modelManageTitle}
        onClick={(e) => e.stopPropagation()}
        className="m-4 flex max-h-[70vh] min-w-0 flex-col overflow-hidden rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-lg)]"
        style={{ width: 'min(560px, 94vw)' }}
      >
        {/* Header */}
        <div className="flex items-start gap-3 border-b border-[var(--color-border)] px-[18px] py-4">
          <div className="grid h-[30px] w-[30px] shrink-0 place-items-center rounded-[var(--radius-md)] bg-[var(--neutral-wash)] text-[var(--color-primary)]">
            <SquaresPlusIcon className="h-4 w-4" />
          </div>
          <div className="min-w-0 flex-1">
            <h3 className="m-0 text-sm font-semibold tracking-[-0.01em] text-[var(--color-foreground)]">{strings.modelManageTitle}</h3>
            <p className="mt-0.5 text-[11.5px] leading-[1.45] text-[var(--color-muted-foreground)]">
              {strings.modelToggleVisibility}.
            </p>
          </div>
          <button
            type="button"
            aria-label={strings.commonClose}
            onClick={onClose}
            className="ml-auto grid h-7 w-7 shrink-0 place-items-center rounded-[var(--radius-md)] border border-transparent bg-transparent text-[var(--color-muted-foreground)] transition-colors hover:border-[var(--color-border)] hover:bg-[var(--color-muted)] hover:text-[var(--color-foreground)]"
          >
            <XMarkIcon className="h-4 w-4" />
          </button>
        </div>

        {/* Filter row */}
        <div className="flex items-center gap-2 border-b border-[var(--color-border)] px-[18px] py-2.5">
          <div className="flex h-[30px] flex-1 items-center gap-2 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-muted)] px-2.5 text-[var(--color-muted-foreground)] transition-colors focus-within:border-[var(--color-primary)]">
            <MagnifyingGlassIcon className="h-3.5 w-3.5" />
            <input
              value={filter}
              onChange={(e) => onFilter(e.target.value)}
              placeholder={strings.modelFilter}
              className="flex-1 border-none bg-transparent text-[12.5px] text-[var(--color-foreground)] outline-none"
            />
          </div>
          <span className="shrink-0 font-mono text-[11px] text-[var(--color-muted-foreground)]">{visibleCount} / {totalCount}</span>
        </div>

        {/* Body */}
        <div className="flex-1 overflow-y-auto px-2.5 pb-2.5 pt-1.5">
          {providers.map((p) => (
            <div key={`mgr-${p.id}`}>
              <div className="sticky top-0 z-[1] flex items-center gap-2 bg-[var(--color-surface)] px-2 pb-1.5 pt-3">
                <ProviderIcon provider={p.id} custom={p.custom} size={18} resolveIcon={resolveIcon} />
                <span className="text-[11px] font-semibold text-[var(--color-foreground)]">{p.name}</span>
                <span className="font-mono text-[10px] text-[var(--color-muted-foreground)]">{p.id}</span>
                <span className="ml-auto font-mono text-[10px] text-[var(--color-muted-foreground)]">{p.models.length}</span>
              </div>
              {p.models.map((m) => {
                const off = m.enabled !== true
                return (
                  <div
                    key={`mgr-${p.id}-${m.id}`}
                    className={`flex items-center gap-2.5 rounded-[var(--radius-md)] px-2 py-2 transition-colors hover:bg-[var(--color-muted)] ${off ? 'opacity-50' : ''}`}
                  >
                    <ProviderIcon provider={p.id} custom={p.custom} size={18} resolveIcon={resolveIcon} />
                    <span className="flex min-w-0 flex-1 flex-col">
                      <span className={`text-[12.5px] leading-snug ${off ? 'text-[var(--color-muted-foreground)]' : 'text-[var(--color-foreground)]'}`}>{m.name || m.id}</span>
                      <span className="mt-px font-mono text-[10px] text-[var(--color-muted-foreground)]">{modelSubline(m.id, m)}</span>
                    </span>
                    {m.recommended && (
                      <span className="shrink-0 rounded-[var(--radius-xs)] border border-[var(--color-border)] bg-[var(--neutral-wash-strong)] px-1.5 py-px text-[10px] font-semibold text-[var(--color-foreground)]">{strings.commonRecommended}</span>
                    )}
                    {generatesImages(m) && (
                      <span className="inline-flex shrink-0 items-center gap-1 rounded-[var(--radius-xs)] border border-[var(--color-border)] bg-[var(--color-muted)] px-1.5 py-px text-[10px] text-[var(--color-muted-foreground)]" title={strings.modelImageOutput}>
                        <SquaresPlusIcon className="h-3 w-3" /> {strings.modelImageOutput}
                      </span>
                    )}
                    <button
                      type="button"
                      role="switch"
                      aria-checked={off ? 'false' : 'true'}
                      aria-label={off ? strings.commonEnable : strings.commonDisable}
                      onClick={() => onToggle(p.id, m.id, off)}
                      className="relative h-[18px] w-8 shrink-0 cursor-pointer rounded-[var(--radius-pill)] border-none bg-[var(--color-border)] transition-colors"
                      style={off ? undefined : { background: 'var(--color-primary)' }}
                    >
                      <span
                        className="absolute top-0.5 h-3.5 w-3.5 rounded-full bg-[var(--color-surface)] shadow-[var(--shadow-sm)] transition-transform"
                        style={{ left: 2, transform: off ? 'none' : 'translateX(14px)' }}
                      />
                    </button>
                  </div>
                )
              })}
            </div>
          ))}
          {providers.length === 0 && (
            <div className="py-8 text-center text-[13px] text-[var(--color-muted-foreground)]">
              {filter ? strings.modelNoMatch : strings.modelNone}
            </div>
          )}
        </div>

        {/* Footer */}
        <div className="flex items-center justify-between border-t border-[var(--color-border)] bg-[var(--color-muted)] px-[18px] py-3">
          <span className="text-[11px] text-[var(--color-muted-foreground)]">
            {strings.modelVisibleCount(visibleCount, totalCount)}
          </span>
          <div className="flex gap-2">
            <button
              type="button"
              onClick={onClose}
              className="inline-flex h-[30px] items-center gap-1.5 rounded-[var(--radius-md)] border border-transparent bg-[var(--color-primary)] px-3.5 text-xs font-medium text-[var(--color-on-primary)] transition-colors hover:bg-[color-mix(in_srgb,var(--color-primary)_88%,var(--color-background))]"
            >
              {strings.commonDone}
            </button>
          </div>
        </div>
      </div>
    </div>
  )
}
