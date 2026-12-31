import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { api } from '../lib/api'
import type { AutomationCheckpoint, AutomationItem, WaitAction, WaitSpec } from '../lib/automation'
import { SelectMenu } from './SelectMenu'

const textInput = 'w-full rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-background)] px-2 py-1.5 text-xs'
const button = 'rounded-[var(--radius-md)] border border-[var(--color-border)] px-2 py-1 font-medium hover:bg-[var(--color-muted)] disabled:opacity-50'
const kinds = ['', 'approval', 'timer', 'event'] as const

export function WaitFields({ value, onChange }: { value: WaitSpec; onChange: (w: WaitSpec) => void }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(!!value.kind)
  return (
    <details open={open} onToggle={e => setOpen(e.currentTarget.open)} className="text-xs">
      <summary className="cursor-pointer font-semibold">{t('automations.wait.before')}{value.kind && ' · ' + t('automations.wait.' + value.kind)}</summary>
      {open && (
        <div className="mt-2 grid gap-2">
          <SelectMenu
            ariaLabel={t('automations.wait.before')}
            value={value.kind}
            options={kinds.map(kind => ({ value: kind, label: t('automations.wait.' + (kind || 'none')) }))}
            onChange={kind => onChange(kind === 'timer' ? { kind, seconds: 60 } : { kind: kind as WaitSpec['kind'] })}
          />
          {value.kind === 'timer' && (
            <label>{t('automations.wait.seconds')}
              <input className={textInput} type="number" min={1} max={(value.timeout_seconds || 86400) - 1} value={value.seconds || ''} onChange={e => onChange({ ...value, seconds: Number(e.target.value) })} />
            </label>
          )}
          {value.kind === 'event' && (
            <label>{t('automations.wait.eventName')}
              <input className={textInput} maxLength={80} value={value.event || ''} onChange={e => onChange({ ...value, event: e.target.value })} />
            </label>
          )}
          {value.kind === 'approval' && (
            <label>{t('automations.wait.receiver')}
              <input autoComplete="off" className={textInput} maxLength={80} value={value.receiver || ''} onChange={e => onChange({ ...value, receiver: e.target.value || undefined })} />
              <span className="text-[var(--color-muted-foreground)]">{t('automations.wait.local')}</span>
            </label>
          )}
          {value.kind && (
            <label>{t('automations.wait.timeout')}
              <input className={textInput} type="number" min={1} max={2678400} placeholder="86400" value={value.timeout_seconds || ''} onChange={e => onChange({ ...value, timeout_seconds: Number(e.target.value) || undefined })} />
            </label>
          )}
        </div>
      )}
    </details>
  )
}

const date = (at: string) => new Date(at).toLocaleString()

function ReceiptDetails({ receipt }: { receipt: AutomationCheckpoint }) {
  const { t } = useTranslation()
  const cp = receipt
  return (
    <div className="border-t border-[var(--color-border)] py-1 [overflow-wrap:anywhere]">
      <p>{date(cp.started)} · {t('automations.wait.' + cp.phase)}</p>
      <p>{t('automations.wait.confirmed')} · {t('automations.wait.' + cp.confirmed)}</p>
      <p className="select-text font-mono">run_id · {cp.run_id}</p>
      <p className="select-text font-mono">wait_id · {cp.wait_id}</p>
      {cp.request_id && <p className="select-text font-mono">request_id · {cp.request_id}</p>}
    </div>
  )
}

export function RunReceipt({ item, refresh }: { item: AutomationItem; refresh: () => Promise<void> }) {
  const { t } = useTranslation()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const cp = item.state.checkpoint
  const history = item.state.history
  if (!cp && !history?.length) return null
  const active = cp && item.state.last_status === 'waiting'
  const allow = cp?.phase === 'waiting' && cp.wait.kind === 'approval'
  const unknown = cp?.phase === 'uncertain'
  const needsAuth = cp?.phase === 'reauthorize'

  async function decide(action: WaitAction) {
    if (!cp || busy) return
    if (unknown && action === 'cancel' && !window.confirm(t('automations.wait.cancelUnknown'))) return
    setError('')
    setBusy(true)
    try {
      await api.automationWait(item.id, { run_id: cp.run_id, wait_id: cp.wait_id, action })
    } catch {
      setError(t('automations.wait.changed'))
    } finally {
      await refresh().catch(() => setError(t('automations.wait.changed')))
      setBusy(false)
    }
  }

  return (
    <div className="min-w-0 space-y-1 text-xs leading-relaxed [overflow-wrap:anywhere]">
      {cp && active ? (
        <div className="space-y-1 rounded-[var(--radius-md)] bg-[var(--color-muted)] p-2">
          <p className="font-semibold">{t('automations.wait.' + (cp.phase === 'waiting' ? cp.wait.kind : cp.phase))}
            {cp.wait.event && ' · ' + cp.wait.event}{cp.due && ' · ' + date(cp.due)}
          </p>
          <p className="text-[var(--color-muted-foreground)]">{item.project_path}</p>
          {cp.target && <p>{cp.target.provider}/{cp.target.model} · {t(cp.target.mode === 'plan' ? 'automations.mode.plan' : cp.target.mode === 'approval' ? 'automations.mode.ask' : 'automations.mode.autopilot')}</p>}
          {cp.wait.receiver && <p>{t(cp.received ? 'automations.wait.receipt' : cp.request_id ? 'automations.wait.sent' : 'automations.wait.submit')} · <strong>{cp.wait.receiver}</strong></p>}
          {unknown && <p>{t('automations.wait.queryOnly')}</p>}
          {needsAuth && <p>{t('automations.wait.signIn')}</p>}
          <p className="text-[var(--color-muted-foreground)]">{date(cp.started)} – {date(cp.deadline)}</p>
          <p>{t('automations.wait.confirmed')} · {t('automations.wait.' + cp.confirmed)}</p>
          {(allow || unknown || needsAuth || cp.phase === 'waiting' || cp.phase === 'ready') && (
            <div className="flex flex-wrap gap-1.5 pt-1">
              {(allow || unknown || needsAuth) && (
                <button type="button" className={button + ' bg-[var(--color-background)] text-[var(--color-primary)]'} disabled={busy} onClick={() => void decide(unknown ? 'query' : needsAuth ? 'reauthorize' : 'approve')}>
                  {t(unknown ? 'automations.wait.check' : needsAuth ? 'automations.wait.recheck' : 'automations.wait.approve')}
                </button>
              )}
              <button type="button" className={button} disabled={busy} onClick={() => void decide('cancel')}>{t('automations.wait.cancel')}</button>
            </div>
          )}
        </div>
      ) : cp && <span>{t('automations.wait.' + cp.phase)}</span>}
      {error && <p role="alert" className="text-[var(--color-error-fg)]">{error}</p>}
      <details className="text-[var(--color-muted-foreground)]">
        <summary className="cursor-pointer">{t('automations.wait.history')}</summary>
        {cp && <ReceiptDetails receipt={cp} />}
        {history?.map(entry => <ReceiptDetails key={entry.run_id} receipt={entry} />)}
      </details>
    </div>
  )
}

// A conversation sees only its own gates. Avoid polling an empty task and
// never instantiate an engine merely to read a waiting automation.
export function TaskWaits({ session }: { session: string }) {
  const { t } = useTranslation()
  const [items, setItems] = useState<AutomationItem[]>([])
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    if (!session) return
    let disposed = false
    let timer: ReturnType<typeof setTimeout>
    async function refresh() {
      clearTimeout(timer)
      if (disposed || document.hidden) return
      const list = await api.taskAutomations(session).catch(() => null)
      if (disposed || !list) return
      const owned = list.filter(a => a.owner_session_id === session && a.context_policy === 'conversation')
      setItems(owned.filter(a => a.state.last_status === 'waiting'))
      if (owned.some(a => a.wait?.kind || a.state.last_status === 'waiting' || a.prompt.startsWith('/'))) timer = setTimeout(refresh, 15000)
    }
    void refresh()
    document.addEventListener('visibilitychange', refresh)
    return () => { disposed = true; clearTimeout(timer); document.removeEventListener('visibilitychange', refresh) }
  }, [session, revision])
  if (!items.length) return null
  return (
    <div className="mb-2 max-h-[34dvh] overflow-auto">
      {items.map(a => (
        <details key={a.id} className="p-1 text-xs">
          <summary className="cursor-pointer">{t('automations.wait.waiting')} · {a.name} · {a.state.checkpoint?.wait.event || a.state.checkpoint?.target?.model}</summary>
          <p className="mb-1 whitespace-pre-wrap">{a.prompt}</p>
          <RunReceipt item={a} refresh={async () => setRevision(n => n + 1)} />
        </details>
      ))}
    </div>
  )
}
