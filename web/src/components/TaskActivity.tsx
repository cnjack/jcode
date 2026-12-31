import { useEffect, useRef, useState } from 'react'
import { ChevronDownIcon, ChevronRightIcon, QueueListIcon } from '@heroicons/react/24/outline'
import { useTranslation } from 'react-i18next'
import { finished } from '../app/activity'
import { useAppDispatch, useAppSelector } from '../app/hooks'
import { chatActions } from '../app/store'
import { api, isAPIError } from '../lib/api'
import type { Activity } from '../lib/types'

export function TaskActivity({ session }: { session: string }) {
  const dispatch = useAppDispatch()
  const { t } = useTranslation()
  const activities = useAppSelector(s => s.chat.activities)
  const boundary = useRef(activities)
  boundary.current = activities
  const connected = useAppSelector(s => s.session.wsConnected)
  const epoch = useAppSelector(s => s.chat.activityEpoch)
  const waiting = useAppSelector(s => s.chat.timeline.filter(row =>
    row.kind === 'approval' && !row.data.resolved && row.data.tool_name === 'subagent',
  ).length)
  const [expanded, setExpanded] = useState(false)
  const [retry, setRetry] = useState(0)
  const [failed, setFailed] = useState(false)

  useEffect(() => {
    if (!session) return
    let current = true
    const known = Object.fromEntries(boundary.current.map(task => [task.id, task.sequence]))
    void api.activities(session).then(tasks => {
      if (!current) return
      setFailed(false)
      dispatch(chatActions.activitiesLoaded({ tasks, known }))
    }, () => {
      if (current) setFailed(true)
    })
    return () => { current = false }
  }, [session, connected, dispatch, retry, epoch])

  if (!activities.length && !waiting) {
    return failed ? (
      <button type="button" className="mb-1 px-2 py-1 text-xs text-[var(--color-error-fg)]" onClick={() => setRetry(n => n + 1)}>
        {t('activity.unavailable')} · {t('common.retry')}
      </button>
    ) : null
  }
  const active = activities.filter(a => !finished(a))
  const attention = activities.filter(a => a.status === 'failed' || a.waiting_for)
  const ordered = [...active, ...activities.filter(finished).reverse()]
  return (
    <section className="relative mb-1 min-w-0 text-xs">
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => setExpanded(!expanded)}
        className="flex max-w-full flex-wrap items-center gap-1.5 rounded-[var(--radius-md)] px-2 py-1.5 text-[var(--color-muted-foreground)] hover:bg-[var(--color-muted)] hover:text-[var(--color-foreground)]"
      >
        <QueueListIcon className="h-4 w-4" />
        {activities.length > 0 && (
          <span aria-live="polite">
            {active.length ? t('activity.active', { n: active.length }) : t('activity.history', { n: activities.length })}
          </span>
        )}
        {waiting > 0 && <span aria-live="polite" className="text-[var(--color-foreground)]">{t('activity.approval', { n: waiting })}</span>}
        {attention.length > 0 && <span className="text-[var(--color-error-fg)]">{t('activity.attention', { n: attention.length })}</span>}
        {expanded ? <ChevronDownIcon className="h-3.5 w-3.5" /> : <ChevronRightIcon className="h-3.5 w-3.5" />}
      </button>
      {expanded && (
        <div className="mt-1 max-h-[min(32dvh,20rem)] overflow-y-auto rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface)] p-1">
          {failed && (
            <button type="button" onClick={() => setRetry(n => n + 1)} className="p-2 text-[var(--color-error-fg)]">
              {t('activity.unavailable')} · {t('common.retry')}
            </button>
          )}
          {waiting > 0 && <p className="p-2 text-[var(--color-muted-foreground)]">{t('activity.approvalHint')}</p>}
          {ordered.map(item => (
            <ActivityRow
              key={item.id}
              session={session}
              item={item}
              parent={activities.find(parent => parent.id === item.parent_id)?.name}
            />
          ))}
        </div>
      )}
    </section>
  )
}

function ActivityRow({ session, item, parent }: { session: string; item: Activity; parent?: string }) {
  const { t } = useTranslation()
  const dispatch = useAppDispatch()
  const [open, setOpen] = useState(false)
  const [result, setResult] = useState<string>()
  const [error, setError] = useState(false)
  const [busy, setBusy] = useState(false)
  const [copied, setCopied] = useState(false)
  const mounted = useRef(false)
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])

  async function request(stop: boolean) {
    setError(false)
    setBusy(true)
    try {
      const next = stop ? await api.stopActivity(session, item.id) : await api.activity(session, item.id)
      if (!mounted.current) return
      const { output, ...summary } = next
      dispatch(chatActions.activityReceived({ task: summary }))
      if (!stop) setResult(output || next.error || t('activity.empty'))
    } catch (err) {
      if (!mounted.current) return
      if (isAPIError(err) && err.status === 404) {
        dispatch(chatActions.activityExpired({ id: item.id, sequence: item.sequence }))
      } else {
        setError(true)
      }
    } finally {
      setBusy(false)
    }
  }

  const parts = [
    item.model, item.last_tool, item.steps && t('activity.steps', { n: item.steps }),
    item.tokens && t('activity.tokens', { n: item.tokens.toLocaleString() }),
  ].filter(Boolean)
  const status = item.waiting_for ? t('activity.waiting') : t(`activity.${item.status}`)
  return (
    <div className="border-b border-[var(--color-border)] px-2 py-1.5 last:border-b-0">
      <div className="flex items-center gap-2">
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setOpen(!open)}
          className="flex min-w-0 flex-1 items-center gap-1.5 rounded-[var(--radius-sm)] py-1 text-left"
        >
          {open ? <ChevronDownIcon className="h-3.5 w-3.5 shrink-0" /> : <ChevronRightIcon className="h-3.5 w-3.5 shrink-0" />}
          <span className="min-w-0 flex-1 truncate font-medium">{parent && parent + ' / '}{item.name}</span>
          <span className="shrink-0 font-mono text-[10px] text-[var(--color-muted-foreground)]">{item.id.slice(-5)}</span>
          <span className={item.status === 'failed' ? 'text-[var(--color-error-fg)]' : 'text-[var(--color-muted-foreground)]'}>{status}</span>
        </button>
        {item.kind !== 'team' && item.status !== 'stopping' && result === undefined && (
          <button
            type="button" disabled={busy}
            onClick={() => {
              setOpen(true)
              void request(!finished(item))
            }}
            className="shrink-0 rounded-[var(--radius-md)] border border-[var(--color-border)] px-2 py-1 hover:bg-[var(--color-muted)] disabled:opacity-50"
          >
            {finished(item) ? t('activity.result') : t('chat.stop')}
          </button>
        )}
      </div>
      {parts.length > 0 && <p className="truncate pl-5 text-[var(--color-muted-foreground)]">{parts.join(' · ')}</p>}
      {open && (
        <div className="space-y-1 py-2 pl-5">
          <p className="break-all font-mono text-[11px] text-[var(--color-muted-foreground)]">{item.id}</p>
          {item.recent?.map(step => (
            <p key={step.index} className="truncate font-mono" title={step.args}>{step.index} · {step.name} {step.args}</p>
          ))}
          {result !== undefined && (
            <>
              <pre className="max-h-44 overflow-auto whitespace-pre-wrap break-words rounded-[var(--radius-sm)] bg-[var(--color-muted)] p-2">{result}</pre>
              <button type="button" onClick={async () => {
                try {
                  await navigator.clipboard.writeText(result)
                  setCopied(true)
                } catch {
                  setError(true)
                }
              }}>{t(copied ? 'chat.delivery.copied' : 'chat.delivery.copy')}</button>
            </>
          )}
          {error && <p role="alert" className="text-[var(--color-error-fg)]">{t('activity.unavailable')}</p>}
        </div>
      )}
    </div>
  )
}
