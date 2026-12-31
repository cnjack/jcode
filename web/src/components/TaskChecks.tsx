import { useEffect, useRef, useState } from 'react'
import { ChevronDownIcon, ChevronRightIcon, ClipboardDocumentCheckIcon } from '@heroicons/react/24/outline'
import { useTranslation } from 'react-i18next'
import { useAppSelector } from '../app/hooks'
import { api } from '../lib/api'
import type { CheckReport } from '../lib/types'

const button = 'rounded-[var(--radius-md)] border border-[var(--color-border)] px-2 py-1.5 hover:bg-[var(--color-muted)] disabled:opacity-50'

export function TaskChecks({ session, readOnly = false }: { session: string; readOnly?: boolean }) {
  const { t } = useTranslation()
  const running = useAppSelector(s => s.chat.isRunning)
  const online = useAppSelector(s => s.session.wsConnected)
  const [report, setReport] = useState<CheckReport | null>(null)
  const [open, setOpen] = useState(false)
  const [logs, setLogs] = useState('')
  const [busy, setBusy] = useState(false)
  const [retryFailed, setRetryFailed] = useState(false)
  const [failed, setFailed] = useState(false)
  const [refresh, setRefresh] = useState(0)
  const sequence = useRef(0)

  useEffect(() => {
    const request = ++sequence.current
    if (!session || running || busy) return
    const abort = new AbortController()
    void api.taskChecks(session, logs, abort.signal).then(result => {
      if (sequence.current !== request || abort.signal.aborted) return
      setReport(result)
      setFailed(false)
    }, () => {
      if (!abort.signal.aborted && request === sequence.current) setFailed(true)
    })
    return () => abort.abort()
  }, [session, running, online, busy, logs, refresh])

  const runAgain = async () => {
    if (!report?.can_retry || readOnly || busy || running) return
    ++sequence.current
    setLogs('')
    setRetryFailed(false)
    setBusy(true)
    setFailed(false)
    try {
      setReport(await api.retryTaskChecks(session, report.id))
    } catch {
      setRetryFailed(true)
    } finally {
      setBusy(false)
    }
  }

  if (!session || (running && !busy)) return null
  if (!report && !failed) return null
  const reload = <button type="button" className={button} onClick={() => { setRetryFailed(false); setRefresh(n => n + 1) }}>{t('checks.refresh')}</button>
  if (!report) return <div className="mb-1 flex items-center gap-2 px-2 text-xs">{t('checks.unavailable')} {reload}</div>
  const blocked = report.results.find(item => item.required && item.status !== 'passed')
  const passed = report.results.filter(item => item.status === 'passed').length
  return (
    <section className="relative mb-1 min-w-0 text-xs" aria-label={t('checks.title')}>
      <button type="button" aria-expanded={open} onClick={() => { setOpen(!open); setLogs('') }}
        className="flex max-w-full items-center gap-1.5 rounded-[var(--radius-md)] px-2 py-1.5 hover:bg-[var(--color-muted)]">
        <ClipboardDocumentCheckIcon className="h-4 w-4 shrink-0" />
        <span aria-live="polite" className={blocked ? 'truncate text-[var(--color-error-fg)]' : 'truncate'}>
          {busy ? t('checks.running') : failed ? t('checks.unavailable') : blocked ? t('checks.blocked', { name: blocked.name }) : t('checks.title') + ' · ' + passed + '/' + report.results.length}
        </span>
        {open ? <ChevronDownIcon className="h-3.5 w-3.5 shrink-0" /> : <ChevronRightIcon className="h-3.5 w-3.5 shrink-0" />}
      </button>
      {open && <div className="max-h-[min(32dvh,20rem)] space-y-2 overflow-y-auto rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-surface)] p-2 [overflow-wrap:anywhere]">
        <p className="text-[var(--color-muted-foreground)]">{report.directory} · {report.revision?.slice(0, 12) || t('checks.unknown')}
          {report.finished && <> · {new Date(report.finished).toLocaleString()}</>}
        </p>
        {retryFailed && <p role="alert">{t('checks.retryFailed')}</p>}
        {report.stale && <p>{t('checks.stale')}</p>}
        {!busy && report.results.map((item, index) => (
          <div key={index}>
            <p className="flex flex-wrap gap-x-1"><strong>{item.name}</strong> · {t('checks.' + item.source)} · {t(item.required ? 'checks.required' : 'checks.advisory')}
              <span className={item.required && item.status !== 'passed' ? 'text-[var(--color-error-fg)]' : ''}>{t('checks.' + item.status)}</span>
              {item.exit != null && item.exit !== 0 && <span>({item.exit})</span>} · {item.duration_ms} ms
            </p>
            {logs === report.id && item.log && <pre className="mt-1 max-h-36 overflow-auto whitespace-pre-wrap rounded-[var(--radius-md)] bg-[var(--color-muted)] p-2">{item.log}</pre>}
          </div>
        ))}
        <div className="flex flex-wrap gap-1.5">
          {!busy && <>
            {reload}
            <button type="button" className={button} onClick={() => setLogs(logs === report.id ? '' : report.id)}>{t(logs === report.id ? 'checks.hide' : 'checks.logs')}</button>
            {!readOnly && report.can_retry && <button type="button" disabled={failed} className={button} onClick={() => void runAgain()}>{t('checks.retry')}</button>}
          </>}
          {busy && !readOnly && <button type="button" className={button} onClick={() => void api.stop(session).catch(() => setFailed(true))}>{t('checks.stop')}</button>}
        </div>
      </div>}
    </section>
  )
}
