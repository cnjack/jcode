/**
 * AutomationsView — scheduled/manual agent runs.
 *
 * Ported from web/src/components/AutomationsView.vue +
 * AutomationEditorDialog.vue. The editor is rendered inline as a modal panel
 * (the React app has no separate AutomationEditorDialog component). Features:
 *   - Automation list: cards with name, cadence chip, status chip, schedule,
 *     next/last run, edit/delete/enable-toggle/run-now actions.
 *   - Create/edit form (modal): name, trigger (manual/hourly/daily/weekly),
 *     day/hour/minute, mode, project path, prompt.
 *   - Run history: filter (all/success/failed) + search + clickable rows.
 *   - Templates: pick a template to prefill the editor.
 *
 * No Redux — the view is self-contained and fetches via the api client.
 */

import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { useTranslation } from 'react-i18next'
import type { TFunction } from 'i18next'
import {
  BoltIcon,
  SparklesIcon,
  PlusIcon,
  PlayIcon,
  TrashIcon,
  PencilIcon,
  ClockIcon,
  XMarkIcon,
  CheckCircleIcon,
  ExclamationCircleIcon,
  CalendarDaysIcon,
  HandRaisedIcon,
  DocumentDuplicateIcon,
  LockClosedIcon,
  ArrowTopRightOnSquareIcon,
} from '@heroicons/react/24/outline'
import { api } from '../lib/api'
import { toDatetimeLocal, toLocalRFC3339, triggerKindLabel } from '../lib/automation'
import type {
  Automation,
  AutomationCadence,
  AutomationCreate,
  AutomationItem,
  AutomationRun,
  AutomationTemplate,
  AutomationTrigger,
  WaitSpec,
} from '../lib/automation'
import type { ProjectInfo, TaskItem } from '../lib/types'
import { RunReceipt, WaitFields } from './AutomationWait'
import { SelectMenu } from './SelectMenu'
import { AutomationModelFields, type ModelChoice } from './AutomationModelFields'

// ─── Local helpers ───────────────────────────────────────────────────────────

type View = 'list' | 'templates'
type StatusFilter = 'all' | 'success' | 'failed'
type CardState = 'waiting' | 'running' | 'error' | 'success' | 'paused' | 'idle'
type FormTrigger = 'manual' | 'hourly' | 'daily' | 'weekly' | 'once' | 'cron'

const WEEKDAY_KEYS = ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat'] as const

function cardState(a: AutomationItem): CardState {
  const s = a.state.last_status
  if (s === 'waiting') return 'waiting'
  if (s === 'running') return 'running'
  if (s === 'error' || s === 'interrupted' || s === 'skipped') return 'error'
  if (!a.enabled) return 'paused'
  return s === 'success' ? 'success' : 'idle'
}

function lastErrorLabel(a: AutomationItem, t: TFunction) {
  switch (a.state.last_error_code) {
    case 'model_auth': return t('automations.routing.auth')
    case 'model_setup':
    case 'model_unavailable': return t('automations.routing.failed')
    default: return a.state.last_error
  }
}

function isRunning(a: AutomationItem): boolean {
  return a.state.last_status === 'running' || a.state.last_status === 'waiting'
}

/** Compact relative time: "just now" / "3m" / "6h 12m" / "3d". */
function relLabel(diff: number, t: TFunction): string {
  const abs = Math.abs(diff)
  const min = 60_000
  const hr = 60 * min
  const day = 24 * hr
  if (abs < min) return t('automations.rel.justNow')
  if (abs < hr) return t('automations.rel.minutes', { n: Math.round(abs / min) })
  if (abs < day) {
    const h = Math.floor(abs / hr)
    const m = Math.round((abs % hr) / min)
    return m ? t('automations.rel.hoursMinutes', { h, m }) : t('automations.rel.hours', { h })
  }
  return t('automations.rel.days', { n: Math.round(abs / day) })
}

function relTime(iso: string, t: TFunction): string {
  return relLabel(Date.now() - new Date(iso).getTime(), t)
}

function relTimeFromNow(iso: string, t: TFunction): string {
  return relLabel(new Date(iso).getTime() - Date.now(), t)
}

function projectName(path: string): string {
  const normalized = path.replace(/[\\/]+$/, '')
  return normalized.split(/[\\/]/).pop() || path
}

function nextRunLabel(a: AutomationItem, t: TFunction): string {
  if (a.trigger.type === 'manual') {
    return lastRunLabel(a, t)
  }
  if (a.trigger.type === 'once') {
    // Prefer the scheduler's seeded slot; fall back to the pinned time while
    // it is still future (unseeded first 30s, or due-but-not-yet-fired), and
    // only show the last-run outcome once the pin itself is past.
    const next = a.state.next_run_at
    if (next && new Date(next).getTime() > Date.now()) {
      return t('automations.nextRunIn', { time: relTimeFromNow(next, t) })
    }
    const at = a.trigger.at
    if (a.enabled && at && new Date(at).getTime() > Date.now()) {
      return t('automations.nextRunIn', { time: relTimeFromNow(at, t) })
    }
    return lastRunLabel(a, t)
  }
  const next = a.state.next_run_at
  if (!next || new Date(next).getTime() <= Date.now()) {
    // Overdue slot awaiting the next tick — a relative "in {time}" would be
    // wrong, so fall back to the timeless schedule string.
    return a.human_schedule
  }
  return t('automations.nextRunIn', { time: relTimeFromNow(next, t) })
}

function lastRunLabel(a: AutomationItem, t: TFunction): string {
  const last = a.state.last_run_at
  if (!last) return t('automations.notRunYet')
  const rel = relTime(last, t)
  if (a.state.last_status === 'success') return t('automations.lastRunOk', { time: rel })
  if (a.state.last_status === 'error') return t('automations.lastRunFailed', { time: rel })
  return rel
}

function runLabel(r: AutomationRun): string {
  return r.start_time ? new Date(r.start_time).toLocaleString() : ''
}

/** Whether the meta row shows "next run" (future fire) or falls back to "last run". */
function usesNextRun(a: AutomationItem): boolean {
  if (a.trigger.type === 'manual') return false
  if (a.trigger.type === 'once') {
    const next = a.state.next_run_at
    if (next && new Date(next).getTime() > Date.now()) return true
    const at = a.trigger.at
    return a.enabled && !!at && new Date(at).getTime() > Date.now()
  }
  return true
}

function modeLabel(mode: string | undefined, t: TFunction): string {
  if (mode === 'approval') return t('automations.mode.ask')
  if (mode === 'plan') return t('automations.mode.plan')
  if (mode === 'auto') return t('automations.mode.auto')
  if (mode === 'full_access') return t('automations.mode.autopilot')
  return mode || t('automations.mode.autopilot')
}

// ─── Cadence chip ────────────────────────────────────────────────────────────

function CadenceChip({ a }: { a: AutomationItem | AutomationTemplate }) {
  const { t } = useTranslation()
  const trig: AutomationTrigger = a.trigger
  let label = t('automations.cadence.schedule')
  let Icon = CalendarDaysIcon
  if (trig.type === 'manual') {
    label = t('automations.cadence.manual')
    Icon = HandRaisedIcon
  } else if (trig.type === 'once') {
    label = t('automations.cadence.once')
    Icon = ClockIcon
  } else if (trig.cadence === 'hourly') {
    label = t('automations.cadence.hourly')
    Icon = ClockIcon
  } else if (trig.cadence === 'daily') {
    label = t('automations.cadence.daily')
    Icon = CalendarDaysIcon
  } else if (trig.cadence === 'weekly') {
    label = t('automations.cadence.weekly')
    Icon = CalendarDaysIcon
  } else if (trig.cadence === 'cron') {
    label = t('automations.cadence.cron')
    Icon = CalendarDaysIcon
  }
  return (
    <span className="inline-flex flex-shrink-0 items-center gap-1 whitespace-nowrap rounded-full bg-[var(--color-muted)] px-2 py-[3px] text-[11px] font-medium leading-none text-[var(--color-muted-foreground)]">
      <Icon className="h-3 w-3" />
      {label}
    </span>
  )
}

// ─── Card status chip ────────────────────────────────────────────────────────

function StatusChip({ state }: { state: CardState }) {
  const { t } = useTranslation()
  if (state === 'success') {
    return (
      <span className="inline-flex flex-shrink-0 items-center gap-1 whitespace-nowrap rounded-full bg-[var(--color-success-bg)] px-[7px] py-[3px] text-[10.5px] font-semibold leading-none text-[var(--color-success-fg)]">
        <CheckCircleIcon className="h-3 w-3" />
        {t('automations.status.ranOk')}
      </span>
    )
  }
  if (state === 'running' || state === 'waiting') {
    return (
      <span className="inline-flex flex-shrink-0 items-center gap-1 whitespace-nowrap rounded-full bg-[var(--accent-wash)] px-[7px] py-[3px] text-[10.5px] font-semibold leading-none text-[var(--color-primary)]">
        {state === 'waiting' ? <ClockIcon className="h-3 w-3" /> : <PlayIcon className="h-3 w-3" />}
        {state === 'waiting' ? t('automations.wait.waiting') : t('automations.status.running')}
      </span>
    )
  }
  return (
    <span className="inline-flex flex-shrink-0 items-center gap-1 whitespace-nowrap rounded-full bg-[var(--color-error-bg)] px-[7px] py-[3px] text-[10.5px] font-semibold leading-none text-[var(--color-error-fg)]">
      <ExclamationCircleIcon className="h-3 w-3" />
      {t('automations.status.failed')}
    </span>
  )
}

// ─── Toggle switch ───────────────────────────────────────────────────────────

function Toggle({
  checked,
  onChange,
  title,
}: {
  checked: boolean
  onChange: (next: boolean) => void
  title?: string
}) {
  return (
    <label title={title} className="inline-flex cursor-pointer">
      <input
        type="checkbox"
        checked={checked}
        onChange={(e) => onChange(e.target.checked)}
        className="hidden"
      />
      <span
        className="relative h-[18px] w-8 rounded-full transition-colors"
        style={{ background: checked ? 'var(--color-primary)' : 'var(--color-muted)' }}
      >
        <span
          className="absolute top-[2px] left-[2px] h-[14px] w-[14px] rounded-full bg-[var(--color-surface)] shadow-[var(--shadow-sm)] transition-transform"
          style={{ transform: checked ? 'translateX(14px)' : 'translateX(0)' }}
        />
      </span>
    </label>
  )
}

// ─── Editor modal ────────────────────────────────────────────────────────────

interface EditorState {
  editing: AutomationItem | null
  prefill: Partial<AutomationCreate> | null
}

interface FormValues {
  wait: WaitSpec
  choice: ModelChoice
  name: string
  trigger: FormTrigger
  hour: number
  minute: number
  weekday: number
  /** 5-field cron expression (trigger === 'cron'). */
  cronExpr: string
  /** datetime-local input value (trigger === 'once'). */
  onceAt: string
  projectPath: string
  ownerSessionID: string
  mode: string
  prompt: string
  enabled: boolean
}

/** Fill trigger-related form fields from a trigger value (mutates + returns base). */
function applyTrigger(trig: AutomationTrigger, base: FormValues): FormValues {
  if (trig.type === 'manual') {
    base.trigger = 'manual'
  } else if (trig.type === 'once') {
    base.trigger = 'once'
    base.onceAt = toDatetimeLocal(trig.at)
  } else if (trig.cadence === 'cron') {
    base.trigger = 'cron'
    base.cronExpr = trig.expr || ''
  } else {
    base.trigger = (trig.cadence as FormTrigger) || 'daily'
    base.hour = trig.hour ?? 9
    base.minute = trig.minute ?? 0
    base.weekday = trig.weekday ?? 1
  }
  return base
}

function buildForm(editing: AutomationItem | null, prefill: Partial<AutomationCreate> | null): FormValues {
  const saved = editing ?? prefill
  const blank: FormValues = {
    wait: saved?.wait ?? { kind: '' },
    choice: { provider: saved?.provider || '', model: saved?.model || '', fallback_model: saved?.fallback_model || '' },
    name: '',
    trigger: 'daily',
    hour: 9,
    minute: 0,
    weekday: 1,
    cronExpr: '',
    onceAt: '',
    projectPath: '',
    ownerSessionID: '',
    mode: 'full_access',
    prompt: '',
    enabled: true,
  }
  if (editing) {
    return applyTrigger(editing.trigger, {
      ...blank,
      name: editing.name,
      projectPath: editing.project_path,
      ownerSessionID: editing.owner_session_id || '',
      mode: editing.mode || 'full_access',
      prompt: editing.prompt,
      enabled: editing.enabled,
    })
  }
  if (prefill) {
    if (prefill.name) blank.name = prefill.name
    if (prefill.prompt) blank.prompt = prefill.prompt
    if (prefill.mode) blank.mode = prefill.mode
    if (prefill.project_path) blank.projectPath = prefill.project_path
    if (prefill.trigger) applyTrigger(prefill.trigger, blank)
  }
  return blank
}

function buildPayload(form: FormValues, runNow: boolean): AutomationCreate {
  let trigger: AutomationTrigger
  let mode = form.mode
  switch (form.trigger) {
    case 'manual':
      trigger = { type: 'manual' }
      break
    case 'once': {
      const at = form.onceAt ? new Date(form.onceAt) : null
      trigger = { type: 'once', at: at && !Number.isNaN(at.getTime()) ? toLocalRFC3339(at) : undefined }
      break
    }
    case 'cron':
      trigger = { type: 'schedule', cadence: 'cron', expr: form.cronExpr.trim() }
      break
    default:
      trigger = {
        type: 'schedule',
        cadence: form.trigger as AutomationCadence,
        hour: form.hour,
        minute: form.minute,
        weekday: form.weekday,
      }
  }
  // A scheduled automation runs unattended, so it must auto-approve.
  if (form.trigger !== 'manual') mode = 'full_access'
  return {
    ...form.choice,
    wait: form.wait,
    name: form.name.trim(),
    prompt: form.prompt.trim(),
    trigger,
    project_path: form.projectPath.trim(),
    mode,
    enabled: form.enabled,
    run_now: runNow,
  }
}

function AutomationEditor({
  state,
  projects,
  conversations,
  onOpenConversation,
  onClose,
  onSaved,
}: {
  state: EditorState
  projects: ProjectInfo[]
  conversations: TaskItem[]
  onOpenConversation?: (conversation: TaskItem) => void
  onClose: () => void
  onSaved: (runNow: boolean) => void
}) {
  const { t } = useTranslation()
  const editing = state.editing
  const [form, setForm] = useState<FormValues>(() => buildForm(editing, state.prefill))
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)

  // Reset the form whenever the editor is (re)opened for a different target.
  useEffect(() => {
    setForm(buildForm(editing, state.prefill))
    setError(null)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [editing, state.prefill])

  const isSchedule = form.trigger !== 'manual'
  const showHour = form.trigger === 'daily' || form.trigger === 'weekly'
  const showWeekday = form.trigger === 'weekly'
  const showMinute = isSchedule && form.trigger !== 'once' && form.trigger !== 'cron'
  const showOnceAt = form.trigger === 'once'
  const showCronExpr = form.trigger === 'cron'
  const conversationBound = editing?.context_policy === 'conversation'
  // The local routing check needs no prompt, name, schedule time or history.
  const preview = useMemo<AutomationCreate>(() => ({
    ...form.choice,
    trigger: { type: isSchedule ? 'schedule' : 'manual' },
    mode: form.mode,
    project_path: form.projectPath,
    context_policy: conversationBound ? 'conversation' : 'isolated',
    owner_session_id: form.ownerSessionID,
  }), [form.choice, isSchedule, form.mode, form.projectPath, conversationBound, form.ownerSessionID])
  const selectableConversations = useMemo(() => {
    const available = conversations.filter(
      (conversation) => !conversation.archived || conversation.uuid === form.ownerSessionID,
    )
    return [...available].sort((a, b) => {
      const aTime = Date.parse(a.updated_at || a.created_at || '') || 0
      const bTime = Date.parse(b.updated_at || b.created_at || '') || 0
      return bTime - aTime
    })
  }, [conversations, form.ownerSessionID])
  const selectedConversation = selectableConversations.find(
    (conversation) => conversation.uuid === form.ownerSessionID,
  )
  const projectLocked = Boolean(
    editing && (editing.context_policy === 'conversation' || editing.workspace_kind === 'scratch'),
  )
  const noProject = conversationBound
    ? (selectedConversation?.workspace_kind || editing?.workspace_kind) === 'scratch'
    : editing?.workspace_kind === 'scratch'
  const selectableProjects = useMemo(() => {
    const byPath = new Map(
      projects
        .filter((project) => project.workspace_kind !== 'scratch')
        .map((project) => [project.path, project]),
    )
    if (!projectLocked && form.projectPath && !byPath.has(form.projectPath)) {
      byPath.set(form.projectPath, { path: form.projectPath, workspace_kind: 'project' })
    }
    return [...byPath.values()].sort((a, b) => projectName(a.path).localeCompare(projectName(b.path)))
  }, [form.projectPath, projectLocked, projects])

  function update<K extends keyof FormValues>(key: K, value: FormValues[K]) {
    setForm((f) => ({ ...f, [key]: value }))
  }

  function updateConversation(sessionID: string) {
    const conversation = selectableConversations.find((item) => item.uuid === sessionID)
    if (!conversation) return
    setForm((current) => ({
      ...current,
      ownerSessionID: conversation.uuid,
      projectPath: conversation.project,
    }))
  }

  async function save(runNow: boolean) {
    setError(null)
    if (!form.name.trim()) {
      setError(t('automations.editor.errName'))
      return
    }
    if (!form.prompt.trim()) {
      setError(t('automations.editor.errPrompt'))
      return
    }
    if (!form.projectPath.trim()) {
      setError(t('automations.editor.errProject'))
      return
    }
    if (form.trigger === 'once' && !form.onceAt) {
      setError(t('automations.editor.errOnceAt'))
      return
    }
    // New one-shots must not point before the current minute (the API's gate);
    // editing an expired one stays allowed so its record is fixable.
    if (!editing && form.trigger === 'once' && form.onceAt) {
      const minuteFloor = new Date()
      minuteFloor.setSeconds(0, 0)
      if (new Date(form.onceAt).getTime() < minuteFloor.getTime()) {
        setError(t('automations.editor.errOnceAtPast'))
        return
      }
    }
    if (form.trigger === 'cron' && !form.cronExpr.trim()) {
      setError(t('automations.editor.errCronExpr'))
      return
    }
    setSaving(true)
    try {
      if (!editing || editing.provider !== (form.choice.provider || undefined) ||
          editing.model !== (form.choice.model || undefined) || editing.fallback_model !== (form.choice.fallback_model || undefined)) {
        await api.automationPreview(preview)
      }
      const payload = buildPayload(form, runNow)
      if (editing) {
        const patch = { ...payload } as Partial<Automation> & { project_path?: string }
        if (conversationBound) {
          patch.owner_session_id = form.ownerSessionID
          delete patch.project_path
        }
        await api.automationUpdate(editing.id, patch)
      } else {
        await api.automationCreate(payload)
      }
      onSaved(runNow)
      onClose()
    } catch (e) {
      setError(e instanceof Error ? e.message : t('automations.editor.errSave'))
    } finally {
      setSaving(false)
    }
  }

  function onSubmit(e: FormEvent) {
    e.preventDefault()
    void save(false)
  }

  return (
    <div
      className="fixed inset-0 z-[var(--z-modal)] grid grid-cols-[minmax(0,1fr)] place-items-center p-3 sm:p-6"
      style={{ background: 'color-mix(in srgb, var(--color-background) 55%, transparent)', backdropFilter: 'blur(3px)' }}
      onClick={onClose}
    >
      <form
        noValidate
        onClick={(e) => e.stopPropagation()}
        onSubmit={onSubmit}
        role="dialog"
        aria-modal="true"
        aria-labelledby="automation-editor-title"
        className="flex max-h-[88vh] w-full max-w-[560px] flex-col rounded-[var(--radius-2xl)] border border-[var(--color-border)] bg-[var(--color-surface)] shadow-[var(--shadow-lg)]"
      >
        <header className="flex items-center justify-between px-5 pb-3 pt-[18px]">
          <h2 id="automation-editor-title" className="text-base font-semibold text-[var(--color-foreground)]">
            {editing ? t('automations.editor.editTitle') : t('automations.new')}
          </h2>
          <button
            type="button"
            aria-label={t('common.close')}
            onClick={onClose}
            className="cursor-pointer rounded-lg p-1 text-[var(--color-muted-foreground)] hover:bg-[var(--color-muted)]"
          >
            <XMarkIcon className="h-5 w-5" />
          </button>
        </header>

        <div className="flex min-h-0 flex-col gap-[14px] overflow-y-auto px-5 pb-4 [&>*]:shrink-0">
          <label className="flex flex-1 flex-col gap-1.5">
            <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.name')}</span>
            <input
              value={form.name}
              onChange={(e) => update('name', e.target.value)}
              placeholder={t('automations.editor.namePlaceholder')}
              className="w-full rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-background)] px-2.5 py-2 text-[13px] text-[var(--color-foreground)] outline-none focus:border-[var(--color-primary)]"
            />
          </label>

          <div className="flex flex-wrap gap-2.5">
            <div className="flex flex-1 min-w-0 flex-col gap-1.5">
              <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.trigger')}</span>
              <SelectMenu
                ariaLabel={t('automations.editor.trigger')}
                value={form.trigger}
                onChange={(value) => update('trigger', value as FormTrigger)}
                options={[
                  { value: 'daily', label: t('automations.cadence.daily') },
                  { value: 'weekly', label: t('automations.cadence.weekly') },
                  { value: 'hourly', label: t('automations.cadence.hourly') },
                  { value: 'cron', label: t('automations.cadence.cron') },
                  { value: 'once', label: t('automations.cadence.once') },
                  { value: 'manual', label: t('automations.cadence.manual') },
                ]}
              />
            </div>

            {showOnceAt && (
              <label className="flex flex-1 min-w-0 flex-col gap-1.5">
                <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.onceAt')}</span>
                <input
                  type="datetime-local"
                  min={toDatetimeLocal(new Date().toISOString())}
                  value={form.onceAt}
                  onChange={(e) => update('onceAt', e.target.value)}
                  className="w-full rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-background)] px-2.5 py-2 text-[13px] text-[var(--color-foreground)] outline-none focus:border-[var(--color-primary)]"
                />
              </label>
            )}

            {showCronExpr && (
              <label className="flex flex-1 min-w-0 flex-col gap-1.5">
                <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.cadence.cron')}</span>
                <input
                  value={form.cronExpr}
                  onChange={(e) => update('cronExpr', e.target.value)}
                  placeholder="*/15 * * * *"
                  className="w-full rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-background)] px-2.5 py-2 font-mono text-[13px] text-[var(--color-foreground)] outline-none focus:border-[var(--color-primary)]"
                />
                <span className="text-[11px] text-[var(--color-muted-foreground)]">
                  {t('automations.editor.cronHint')}
                </span>
              </label>
            )}

            {showWeekday && (
              <div className="flex flex-1 min-w-0 flex-col gap-1.5">
                <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.day')}</span>
                <SelectMenu
                  ariaLabel={t('automations.editor.day')}
                  value={String(form.weekday)}
                  onChange={(value) => update('weekday', Number(value))}
                  options={WEEKDAY_KEYS.map((key, index) => ({
                    value: String(index),
                    label: t(`automations.weekday.${key}`),
                  }))}
                />
              </div>
            )}

            {showHour && (
              <div className="flex flex-1 min-w-0 flex-col gap-1.5">
                <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.hour')}</span>
                <SelectMenu
                  ariaLabel={t('automations.editor.hour')}
                  value={String(form.hour)}
                  onChange={(value) => update('hour', Number(value))}
                  options={Array.from({ length: 24 }, (_, hour) => ({
                    value: String(hour),
                    label: String(hour).padStart(2, '0'),
                  }))}
                />
              </div>
            )}

            {showMinute && (
              <div className="flex flex-1 min-w-0 flex-col gap-1.5">
                <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.minute')}</span>
                <SelectMenu
                  ariaLabel={t('automations.editor.minute')}
                  value={String(form.minute)}
                  onChange={(value) => update('minute', Number(value))}
                  options={Array.from({ length: 60 }, (_, minute) => ({
                    value: String(minute),
                    label: `:${String(minute).padStart(2, '0')}`,
                  }))}
                />
              </div>
            )}
          </div>

          {conversationBound && (
            <div className="flex flex-1 flex-col gap-1.5">
              <span className="text-xs font-semibold text-[var(--color-foreground)]">
                {t('automations.editor.runsIn')}
              </span>
              <div className="flex min-w-0 items-center gap-2">
                <SelectMenu
                  ariaLabel={t('automations.editor.runsIn')}
                  className="min-w-0 flex-1"
                  value={form.ownerSessionID}
                  onChange={updateConversation}
                  options={[
                    ...(!selectedConversation && form.ownerSessionID
                      ? [{
                          value: form.ownerSessionID,
                          label: `${t('sidebar.untitled')} · ${form.ownerSessionID.slice(0, 8)}`,
                          description: noProject ? t('workspace.noProject') : projectName(form.projectPath),
                        }]
                      : []),
                    ...selectableConversations.map((conversation) => ({
                      value: conversation.uuid,
                      label: conversation.title?.trim() || t('sidebar.untitled'),
                      description: conversation.workspace_kind === 'scratch'
                        ? t('workspace.noProject')
                        : projectName(conversation.project),
                    })),
                  ]}
                />
                {selectedConversation && onOpenConversation && (
                  <button
                    type="button"
                    aria-label={t('automations.editor.openConversation')}
                    title={t('automations.editor.openConversation')}
                    onClick={() => onOpenConversation(selectedConversation)}
                    className="grid h-[38px] w-[38px] shrink-0 place-items-center rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-background)] text-[var(--color-muted-foreground)] transition-colors hover:border-[var(--color-muted-foreground)] hover:text-[var(--color-foreground)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-primary)]"
                  >
                    <ArrowTopRightOnSquareIcon className="h-4 w-4" />
                  </button>
                )}
              </div>
            </div>
          )}

          <div className="flex flex-1 flex-col gap-1.5">
            <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.project')}</span>
            {projectLocked ? (
              <div
                role="textbox"
                aria-readonly="true"
                aria-label={t('automations.editor.project')}
                className="flex min-w-0 items-center gap-2 rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-muted)] px-2.5 py-2 text-[13px] text-[var(--color-foreground)]"
              >
                <LockClosedIcon className="h-3.5 w-3.5 shrink-0 text-[var(--color-muted-foreground)]" />
                <span className="truncate" title={noProject ? undefined : form.projectPath}>
                  {noProject ? t('workspace.noProject') : projectName(form.projectPath)}
                </span>
              </div>
            ) : (
              <SelectMenu
                ariaLabel={t('automations.editor.project')}
                value={form.projectPath}
                placeholder={t('automations.editor.projectPlaceholder')}
                onChange={(value) => update('projectPath', value)}
                options={selectableProjects.map((project) => ({
                  value: project.path,
                  label: projectName(project.path),
                }))}
              />
            )}
            {!projectLocked && form.projectPath && (
              <span
                className="min-w-0 truncate text-[11px] text-[var(--color-muted-foreground)]"
                title={form.projectPath}
              >
                {form.projectPath}
              </span>
            )}
          </div>

          {!isSchedule && !conversationBound ? (
            <div className="flex flex-1 flex-col gap-1.5">
              <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.mode')}</span>
              <SelectMenu
                ariaLabel={t('automations.editor.mode')}
                value={form.mode}
                onChange={(value) => update('mode', value)}
                options={[
                  { value: 'full_access', label: t('automations.mode.autopilot') },
                  { value: 'approval', label: t('automations.mode.ask') },
                  { value: 'plan', label: t('automations.mode.plan') },
                ]}
              />
            </div>
          ) : null}

          <WaitFields value={form.wait} onChange={w => update('wait', w)} />
          <AutomationModelFields value={form.choice} onChange={(choice) => update('choice', choice)} preview={preview} />
          <label className="flex flex-col gap-1.5">
            <span className="text-xs font-semibold text-[var(--color-foreground)]">{t('automations.editor.prompt')}</span>
            <textarea
              value={form.prompt}
              onChange={(e) => update('prompt', e.target.value)}
              rows={4}
              placeholder={t('automations.editor.promptPlaceholder')}
              className="w-full resize-y rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-background)] px-2.5 py-2 font-sans text-[13px] leading-relaxed text-[var(--color-foreground)] outline-none focus:border-[var(--color-primary)]"
            />
          </label>

          {error && <p className="text-xs text-[var(--color-destructive)]">{error}</p>}
        </div>

        <footer className="flex shrink-0 items-center justify-end gap-3 rounded-b-[var(--radius-2xl)] border-t border-[var(--color-border)] bg-[var(--color-muted)] px-3 py-3 sm:px-5">
          <span className="hidden min-w-0 flex-1 text-[11px] text-[var(--color-muted-foreground)] sm:block">
            {!editing && t('automations.editor.footerHint')}
          </span>
          <div className="flex flex-wrap justify-end gap-2">
            <button
              type="button"
              onClick={onClose}
              className="cursor-pointer whitespace-nowrap rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface)] px-3 py-1.5 text-[12.5px] transition-colors hover:bg-[var(--color-muted)] disabled:cursor-not-allowed disabled:opacity-55"
            >
              {t('common.cancel')}
            </button>
            {!editing && (
              <button
                type="button"
                disabled={saving}
                onClick={() => void save(true)}
                className="cursor-pointer whitespace-nowrap rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface)] px-3 py-1.5 text-[12.5px] transition-colors hover:bg-[var(--color-muted)] disabled:cursor-not-allowed disabled:opacity-55"
              >
                {t('automations.editor.createAndRun')}
              </button>
            )}
            <button
              type="submit"
              disabled={saving}
              className="cursor-pointer whitespace-nowrap rounded-[var(--radius-lg)] bg-[var(--color-primary)] px-3.5 py-1.5 text-[12.5px] font-medium text-[var(--color-on-primary)] transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-55"
            >
              {editing ? t('common.save') : t('automations.editor.create')}
            </button>
          </div>
        </footer>
      </form>
    </div>
  )
}

// ─── Main view ───────────────────────────────────────────────────────────────

// A brand new workspace has no session metadata yet. Offer the current
// local project, without selecting a directory on the user's behalf.
async function automationProjects(): Promise<ProjectInfo[]> {
  const projects = await api.projects().catch(() => null)
  if (!projects) return []
  if (projects.some(project => project.workspace_kind !== 'scratch')) return projects
  const active = await api.health().catch(() => null)
  const path = active?.project || active?.pwd
  if (active?.workspace_kind !== 'project' || !path || path.includes('://')) return projects
  return [...projects, { path, workspace_kind: 'project' }]
}

export function AutomationsView({
  onOpenRun,
  onOpenConversation,
}: {
  onOpenRun?: (run: AutomationRun) => void
  onOpenConversation?: (conversation: TaskItem) => void
}) {
  const { t } = useTranslation()
  const [items, setItems] = useState<AutomationItem[]>([])
  const [runs, setRuns] = useState<AutomationRun[]>([])
  const [templates, setTemplates] = useState<AutomationTemplate[]>([])
  const [projects, setProjects] = useState<ProjectInfo[]>([])
  const [conversations, setConversations] = useState<TaskItem[]>([])
  const [loading, setLoading] = useState(true)

  const [view, setView] = useState<View>('list')
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all')
  const [search, setSearch] = useState('')

  const [editor, setEditor] = useState<EditorState | null>(null)
  const refreshRevision = useRef(0)
  const checkStartedRun = useRef(false)

  async function fetchAll() {
    const revision = ++refreshRevision.current
    const [autoList, runList, conversationList] = await Promise.all([
      api.automations(),
      api.automationRuns(),
      api.tasks().catch(() => [] as TaskItem[]),
    ])
    if (revision !== refreshRevision.current) return
    setItems(autoList)
    setRuns(runList)
    setConversations(conversationList)
  }

  // A 202 may arrive before the scheduler claims the run. Refresh once
  // after a start, then only while running or while a schedule is armed.
  // Hidden windows and idle manual lists do no background polling.
  useEffect(() => {
    if (view !== 'list' || editor) return
    const running = checkStartedRun.current || items.some(a => a.state.last_status === 'running' || ['ready', 'sending', 'query'].includes(a.state.checkpoint?.phase || ''))
    const parked = items.some(a => a.state.last_status === 'waiting')
    const scheduled = parked || items.some((a) => a.enabled && a.trigger.type !== 'manual')
    if (!running && !scheduled) return
    let disposed = false
    let inFlight = false
    let timer: ReturnType<typeof setTimeout>
    const revision = refreshRevision.current
    const schedule = () => {
      if (!disposed && !document.hidden) timer = setTimeout(refresh, running ? 1200 : parked ? 8000 : 30000)
    }
    async function refresh() {
      clearTimeout(timer)
      if (inFlight || disposed || document.hidden) return
      inFlight = true
      try {
        const next = await api.automations()
        if (disposed || refreshRevision.current !== revision) return
        const changed = checkStartedRun.current || next.length !== items.length || next.some((a, i) => {
          const prev = items[i]
          return a.id !== prev?.id || a.updated_at !== prev.updated_at || a.enabled !== prev.enabled ||
            a.state.checkpoint?.wait_id !== prev.state.checkpoint?.wait_id || a.state.checkpoint?.phase !== prev.state.checkpoint?.phase ||
            a.state.last_status !== prev.state.last_status || a.state.last_run_at !== prev.state.last_run_at ||
            a.state.next_run_at !== prev.state.next_run_at
        })
        if (changed) {
          const recent = await api.automationRuns().catch(() => null)
          if (disposed || refreshRevision.current !== revision) return
          checkStartedRun.current = false
          setItems(next)
          if (recent) setRuns(recent)
        }
      } catch {
        // Keep the last visible status through a temporary disconnect.
      } finally {
        inFlight = false
        schedule()
      }
    }
    const onVisibility = () => {
      clearTimeout(timer)
      if (!document.hidden) void refresh()
    }
    schedule()
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      disposed = true
      clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [items, view, editor])

  useEffect(() => {
    let cancelled = false
    Promise.all([
      api.automations(),
      api.automationRuns(),
      api.automationTemplates(),
      automationProjects(),
      api.tasks().catch(() => [] as TaskItem[]),
    ])
      .then(([autoList, runList, tplList, projectList, conversationList]) => {
        if (cancelled) return
        setItems(autoList)
        setRuns(runList)
        setTemplates(tplList)
        setProjects(projectList)
        setConversations(conversationList)
      })
      .catch(() => {})
      .finally(() => {
        if (!cancelled) setLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [])

  const filteredRuns = useMemo(() => {
    const q = search.trim().toLowerCase()
    return runs.filter((r) => {
      if (statusFilter === 'success' && r.terminal_status !== 'success') return false
      if (statusFilter === 'failed' && r.terminal_status !== 'error') return false
      if (q && !r.title.toLowerCase().includes(q)) return false
      return true
    })
  }, [runs, statusFilter, search])

  const conversationsByID = useMemo(
    () => new Map(conversations.map((conversation) => [conversation.uuid, conversation])),
    [conversations],
  )

  // ── Mutations (refetch after each so cards/runs reflect server state) ──
  function newAutomation() {
    setEditor({ editing: null, prefill: null })
  }
  function editAutomation(item: AutomationItem) {
    setEditor({ editing: item, prefill: null })
  }
  function fromTemplate(tpl: AutomationTemplate) {
    setEditor({
      editing: null,
      prefill: { name: tpl.name, prompt: tpl.prompt, trigger: tpl.trigger, mode: tpl.suggest_mode },
    })
    setView('list')
  }
  async function remove(id: string) {
    await api.automationDelete(id).catch(() => {})
    await fetchAll()
  }
  async function setEnabled(a: AutomationItem, enabled: boolean) {
    await api.automationUpdate(a.id, { enabled }).catch(() => {})
    await fetchAll()
  }
  async function runNow(id: string) {
    await api.automationRunNow(id).catch(() => {})
    checkStartedRun.current = true
    await fetchAll()
  }

  return (
    <div className="page-surface flex min-h-0 flex-1 flex-col">
      <header className="flex min-h-[var(--header-height)] shrink-0 flex-wrap items-center gap-2 border-b border-[var(--color-border)] bg-[var(--color-surface)] px-4 py-2">
        <SparklesIcon className="h-4 w-4 text-[var(--color-primary)]" />
        <h1 className="flex-1 text-sm font-medium">{t('nav.automations')}</h1>
        <div className="flex gap-0.5 rounded-full bg-[var(--color-muted)] p-0.5 max-sm:order-last max-sm:w-full max-sm:[&>button]:flex-1">
          <button
            type="button"
            onClick={() => setView('list')}
            className={
              'rounded-full px-2.5 py-1 text-xs transition-colors ' +
              (view === 'list'
                ? 'bg-[var(--color-surface)] text-[var(--color-foreground)] shadow-[var(--shadow-sm)]'
                : 'text-[var(--color-muted-foreground)]')
            }
          >
            {t('automations.tabYours')}
          </button>
          <button
            type="button"
            onClick={() => setView('templates')}
            className={
              'rounded-full px-2.5 py-1 text-xs transition-colors ' +
              (view === 'templates'
                ? 'bg-[var(--color-surface)] text-[var(--color-foreground)] shadow-[var(--shadow-sm)]'
                : 'text-[var(--color-muted-foreground)]')
            }
          >
            {t('automations.tabTemplates')}
          </button>
        </div>
        <button
          type="button"
          onClick={newAutomation}
          className="inline-flex items-center gap-1.5 rounded-[var(--radius-lg)] bg-[var(--color-primary)] px-3 py-1.5 text-[12.5px] font-medium text-[var(--color-on-primary)] transition-opacity hover:opacity-90"
        >
          <PlusIcon className="h-3.5 w-3.5" />
          {t('automations.new')}
        </button>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto w-full max-w-3xl px-5">
          {view === 'list' ? (
            loading && !items.length ? (
              <div className="py-7 text-[13.5px] text-[var(--color-muted-foreground)]">{t('common.loading')}</div>
            ) : !items.length ? (
              // ── Empty state ──
              <div className="flex flex-1 flex-col items-center justify-center py-16 text-center">
                <div className="mb-1 grid h-10 w-10 place-items-center rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface)] text-[var(--color-muted-foreground)]">
                  <BoltIcon className="h-5 w-5" />
                </div>
                <h2 className="mt-2.5 text-[15px] font-semibold text-[var(--color-foreground)]">{t('automations.emptyTitle')}</h2>
                <p className="mt-2.5 max-w-[380px] text-[13px] leading-relaxed text-[var(--color-muted-foreground)]">
                  {t('automations.lede')}
                </p>
                <div className="mt-3 flex gap-2">
                  <button
                    type="button"
                    onClick={newAutomation}
                    className="rounded-[var(--radius-lg)] bg-[var(--color-primary)] px-3 py-1.5 text-[12.5px] font-medium text-[var(--color-on-primary)]"
                  >
                    {t('automations.new')}
                  </button>
                  <button
                    type="button"
                    onClick={() => setView('templates')}
                    className="rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface)] px-3 py-1.5 text-[12.5px] font-medium transition-colors hover:bg-[var(--color-muted)]"
                  >
                    {t('automations.browseTemplates')}
                  </button>
                </div>
              </div>
            ) : (
              <>
                <p className="py-[18px] text-[13px] leading-relaxed text-[var(--color-muted-foreground)]">
                  {t('automations.lede')}
                </p>

                {/* ── Cards ── */}
                <div className="grid grid-cols-[repeat(auto-fill,minmax(min(300px,100%),1fr))] gap-3.5 pb-1.5">
                  {items.map((a) => {
                    const cs = cardState(a)
                    const ownerConversation = a.owner_session_id
                      ? conversationsByID.get(a.owner_session_id)
                      : undefined
                    const ownerTitle = ownerConversation?.title?.trim()
                      || (a.owner_session_id ? `${t('sidebar.untitled')} · ${a.owner_session_id.slice(0, 8)}` : '')
                    const stripColor =
                      cs === 'success'
                        ? 'var(--color-success)'
                        : cs === 'error'
                          ? 'var(--color-destructive)'
                          : cs === 'running' || cs === 'waiting'
                            ? 'var(--color-primary)'
                            : 'var(--color-border)'
                    return (
                      <div
                        key={a.id}
                        className="relative flex flex-col gap-2 overflow-hidden rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-background)] pb-3 pt-3.5 pl-3.5 pr-3.5 transition-[box-shadow] hover:shadow-[var(--shadow-sm)]"
                        style={{ opacity: cs === 'paused' ? 0.7 : 1 }}
                      >
                        {/* status strip */}
                        <span
                          aria-hidden
                          className="absolute top-0 bottom-0 left-0 w-[3px]"
                          style={{ background: stripColor }}
                        />
                        <div className="flex items-center justify-between gap-2">
                          <div className="flex min-w-0 items-center gap-2">
                            <span className="truncate text-sm font-semibold">{a.name}</span>
                            <CadenceChip a={a} />
                          </div>
                          {cs !== 'paused' && cs !== 'idle' && <StatusChip state={cs} />}
                        </div>

                        <p className={(cs === 'waiting' ? 'max-h-32 overflow-y-auto whitespace-pre-wrap [overflow-wrap:anywhere]' : 'line-clamp-2') + ' min-h-[2.6em] text-[12.5px] leading-relaxed text-[var(--color-muted-foreground)]'}>
                          {a.prompt}
                        </p>

                        <RunReceipt item={a} refresh={fetchAll} />

                        {/* meta grid */}
                        <div className="mt-1 grid grid-cols-[auto_1fr] items-center gap-x-3 gap-y-1 border-t border-[var(--color-border)] pt-2.5">
                          <span className="font-mono text-[9.5px] font-semibold uppercase tracking-[0.06em] text-[var(--color-muted-foreground)]">
                            {t('automations.meta.schedule')}
                          </span>
                          <span className="truncate text-xs text-[var(--color-foreground)]">{a.human_schedule}</span>
                          {a.context_policy === 'conversation' && (
                            <>
                              <span className="font-mono text-[9.5px] font-semibold uppercase tracking-[0.06em] text-[var(--color-muted-foreground)]">
                                {t('automations.meta.runsIn')}
                              </span>
                              {ownerConversation && onOpenConversation ? (
                                <button
                                  type="button"
                                  title={t('automations.editor.openConversation')}
                                  onClick={() => onOpenConversation(ownerConversation)}
                                  className="flex min-w-0 items-center gap-1 text-left text-xs text-[var(--color-foreground)] hover:text-[var(--color-primary)] focus-visible:outline-none focus-visible:underline"
                                >
                                  <span className="truncate">{ownerTitle}</span>
                                  <ArrowTopRightOnSquareIcon className="h-3 w-3 shrink-0" />
                                </button>
                              ) : (
                                <span className="truncate text-xs text-[var(--color-foreground)]">{ownerTitle}</span>
                              )}
                            </>
                          )}
                          <span className="font-mono text-[9.5px] font-semibold uppercase tracking-[0.06em] text-[var(--color-muted-foreground)]">
                            {usesNextRun(a) ? t('automations.meta.nextRun') : t('automations.meta.lastRun')}
                          </span>
                          <span
                            className={
                              'truncate text-xs ' +
                              (usesNextRun(a) && a.enabled
                                ? 'font-semibold tabular-nums text-[var(--color-primary)]'
                                : 'text-[var(--color-foreground)]')
                            }
                          >
                            {nextRunLabel(a, t)}
                          </span>

                          {a.state.last_target && (
                            <>
                              <span className="font-mono text-[9.5px] font-semibold uppercase tracking-[0.06em] text-[var(--color-muted-foreground)]">
                                {t('automations.routing.last')}
                              </span>
                              <span className="text-xs [overflow-wrap:anywhere]">
                                {a.state.last_target.source === 'fallback' && t('automations.routing.usingFallback') + ' · '}
                                {a.state.last_target.provider}/{a.state.last_target.model}
                              </span>
                            </>
                          )}
                          {a.state.last_error && cs !== 'waiting' && (
                            <p className="col-span-2 text-xs leading-relaxed text-[var(--color-error-fg)] [overflow-wrap:anywhere]">
                              {lastErrorLabel(a, t)}{' '}
                              <button type="button" onClick={() => editAutomation(a)} className="underline">{t('common.edit')}</button>
                            </p>
                          )}
                          <div className="col-span-2 mt-1 flex items-center gap-0.5">
                            <button
                              type="button"
                              disabled={isRunning(a) && !!a.state.checkpoint}
                              title={t('common.edit')}
                              onClick={() => editAutomation(a)}
                              className="cursor-pointer rounded-[var(--radius-md)] p-1 text-[var(--color-muted-foreground)] transition-colors hover:bg-[var(--color-muted)] hover:text-[var(--color-foreground)]"
                            >
                              <PencilIcon className="h-4 w-4" />
                            </button>
                            <button
                              type="button"
                              disabled={isRunning(a) && !!a.state.checkpoint}
                              title={t('common.delete')}
                              onClick={() => void remove(a.id)}
                              className="cursor-pointer rounded-[var(--radius-md)] p-1 text-[var(--color-muted-foreground)] transition-colors hover:bg-[var(--color-muted)] hover:text-[var(--color-destructive)]"
                            >
                              <TrashIcon className="h-4 w-4" />
                            </button>
                            <div className="flex-1" />
                            {!(isRunning(a) && a.state.checkpoint) && <Toggle
                              checked={a.enabled}
                              onChange={(next) => void setEnabled(a, next)}
                              title={a.enabled ? t('automations.enabled') : t('automations.disabled')}
                            />}
                            <button
                              type="button"
                              title={t('automations.runNow')}
                              disabled={isRunning(a)}
                              onClick={() => void runNow(a.id)}
                              className={
                                'grid h-[26px] w-[26px] cursor-pointer place-items-center rounded-[var(--radius-md)] transition-colors disabled:cursor-not-allowed disabled:opacity-45 ' +
                                (isRunning(a)
                                  ? 'text-[var(--color-primary)]'
                                  : 'text-[var(--color-muted-foreground)] hover:bg-[var(--color-muted)] hover:text-[var(--color-foreground)]')
                              }
                            >
                              <PlayIcon className="h-4 w-4" />
                            </button>
                          </div>
                        </div>
                      </div>
                    )
                  })}
                </div>

                {/* ── Recent runs ── */}
                <div className="mb-3 mt-7 flex items-center justify-between">
                  <h2 className="text-[15px] font-semibold">{t('automations.recentRuns')}</h2>
                  {runs.length > 0 && (
                    <div className="flex items-center gap-2">
                      <SelectMenu
                        ariaLabel={t('automations.filterRuns')}
                        value={statusFilter}
                        onChange={(value) => setStatusFilter(value as StatusFilter)}
                        size="sm"
                        className="w-[110px]"
                        options={[
                          { value: 'all', label: t('automations.filterAll') },
                          { value: 'success', label: t('automations.filterSuccess') },
                          { value: 'failed', label: t('automations.filterFailed') },
                        ]}
                      />
                      <input
                        value={search}
                        onChange={(e) => setSearch(e.target.value)}
                        placeholder={t('automations.searchRuns', { n: runs.length })}
                        className="h-8 min-w-[220px] rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-background)] px-2.5 text-[12.5px] text-[var(--color-foreground)] outline-none focus:border-[var(--color-primary)]"
                      />
                    </div>
                  )}
                </div>

                {filteredRuns.length === 0 ? (
                  <div className="py-3.5 text-[13px] text-[var(--color-muted-foreground)]">{t('automations.noRuns')}</div>
                ) : (
                  <div className="mb-6 overflow-hidden rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-background)]">
                    {filteredRuns.map((r, idx) => {
                      const st =
                        r.terminal_status === 'success'
                          ? 'success'
                          : r.terminal_status === 'error'
                            ? 'error'
                            : 'running'
                      const barColor =
                        st === 'success'
                          ? 'var(--color-success)'
                          : st === 'error'
                            ? 'var(--color-destructive)'
                            : 'var(--color-primary)'
                      return (
                        <div
                          key={r.session_id}
                          role="button"
                          tabIndex={0}
                          onClick={() => onOpenRun?.(r)}
                          onKeyDown={(e) => {
                            if (e.key === 'Enter' || e.key === ' ') {
                              e.preventDefault()
                              onOpenRun?.(r)
                            }
                          }}
                          className={
                            'relative block w-full cursor-pointer px-4 py-3 pl-[18px] text-left transition-colors hover:bg-[var(--neutral-wash-soft)] ' +
                            (idx < filteredRuns.length - 1 ? 'border-b border-[var(--color-border)]' : '')
                          }
                        >
                          <span
                            aria-hidden
                            className="absolute top-1.5 bottom-1.5 left-0 w-[3px] rounded-full"
                            style={{ background: barColor }}
                          />
                          <div className="flex min-w-0 flex-col gap-0.5">
                            <span className="text-[13.5px] font-medium">{r.title || t('automations.runFallback')}</span>
                            <div className="inline-flex items-center gap-2 text-[11.5px] tabular-nums text-[var(--color-muted-foreground)]">
                              <span>{runLabel(r)}</span>
                              <span className="text-[var(--color-border)]">·</span>
                              <span className="rounded-[var(--radius-sm)] bg-[var(--color-muted)] px-1.5 py-px text-[10.5px] font-semibold text-[var(--color-muted-foreground)]">
                                {triggerKindLabel(r.trigger_kind, t)}
                              </span>
                              {!!r.artifact_count && (
                                <span className="inline-flex items-center gap-1 rounded-[var(--radius-sm)] bg-[var(--color-muted)] px-1.5 py-px text-[10.5px] font-semibold text-[var(--color-muted-foreground)]">
                                  <DocumentDuplicateIcon className="h-3 w-3" />
                                  {r.artifact_count}
                                  {r.artifact_unseen && <span className="h-1.5 w-1.5 rounded-full bg-[var(--color-accent-neutral)]" />}
                                </span>
                              )}
                            </div>
                            {r.model && <span className="truncate text-[11px] text-[var(--color-muted-foreground)]">{r.provider}/{r.model}</span>}
                            {r.error_reason && (
                              <span className="mt-0.5 text-[11.5px] leading-relaxed text-[var(--color-error-fg)]">
                                {r.error_reason}
                              </span>
                            )}
                          </div>
                        </div>
                      )
                    })}
                  </div>
                )}
              </>
            )
          ) : (
            // ── Templates ──
            <>
              <p className="py-[18px] text-[13px] leading-relaxed text-[var(--color-muted-foreground)]">
                {t('automations.templatesLede')}
              </p>
              <div className="grid grid-cols-[repeat(auto-fill,minmax(min(300px,100%),1fr))] gap-3.5 pb-6">
                {templates.map((tpl) => (
                  <button
                    key={tpl.id}
                    type="button"
                    onClick={() => fromTemplate(tpl)}
                    className="flex cursor-pointer flex-col gap-2 rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-background)] p-4 text-left transition-colors hover:border-[var(--color-primary)] hover:shadow-[var(--shadow-sm)]"
                  >
                    <div className="mb-0.5 flex items-center justify-between gap-2">
                      <span className="text-sm font-semibold">{tpl.name}</span>
                      <span className="rounded-full bg-[var(--accent-wash)] px-2 py-0.5 text-[10.5px] font-semibold text-[var(--color-primary)]">
                        {tpl.badge}
                      </span>
                    </div>
                    <p className="line-clamp-2 text-[12.5px] leading-relaxed text-[var(--color-muted-foreground)]">
                      {tpl.description}
                    </p>
                    <div className="mt-0.5 flex items-center gap-1.5 text-[11.5px] text-[var(--color-muted-foreground)]">
                      {modeLabel(tpl.suggest_mode, t)} ·{' '}
                      {tpl.trigger.type === 'manual'
                        ? t('automations.triggerManual')
                        : t('automations.triggerSchedule')}
                    </div>
                  </button>
                ))}
                {!templates.length && (
                  <div className="py-7 text-[13.5px] text-[var(--color-muted-foreground)]">{t('automations.templatesNone')}</div>
                )}
              </div>
            </>
          )}
        </div>
      </div>

      {editor && (
        <AutomationEditor
          state={editor}
          projects={projects}
          conversations={conversations}
          onOpenConversation={onOpenConversation}
          onClose={() => setEditor(null)}
          onSaved={(runNow) => {
            checkStartedRun.current = runNow
            void fetchAll()
          }}
        />
      )}
    </div>
  )
}
