import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useAppSelector } from '../app/hooks'
import { api } from '../lib/api'
import type { SessionSpending } from '../lib/types'

const usd = (value: number) => value > 0 && value < 0.0001 ? '< $0.0001' : '$' + value.toFixed(4)

export function SpendingTotals({ data }: { data: SessionSpending }) {
  const { t } = useTranslation()
  return (
    <div className="mt-1 space-y-0.5 text-[11px] text-[var(--color-muted-foreground)]">
      <p>{t('spending.reported')} {data.reported.toLocaleString()} · {t('spending.estimated')} {data.estimated.toLocaleString()}</p>
      {data.unknown > 0 && <p>{t('spending.unknownUsage', { n: data.unknown })}</p>}
      {data.calls > 0 && (
        <p>{t('spending.cost')} {data.unpriced < data.calls ? usd(data.priced_usd) : '—'}
          {data.unpriced > 0 && <> · {t('spending.noPrice', { n: data.unpriced })}</>}
        </p>
      )}
      {data.unavailable && <p role="alert">{t('spending.incomplete')}</p>}
    </div>
  )
}

// Keep the normal toolbar unchanged until the user enables a limit. Fetch
// per-call details only while the context popover is mounted.
export function useSessionSpending(session: string) {
  const { t } = useTranslation()
  const [snapshot, setSnapshot] = useState<{ session: string; data: SessionSpending }>()
  const current = snapshot?.session === session ? snapshot.data : undefined
  const capped = !!current?.limit
  const connected = useAppSelector(s => s.session.wsConnected)
  const tick = useAppSelector(s => capped ? s.chat.tokenSnapshot : null)
  const boundSession = useRef(session)
  boundSession.current = session
  const generation = useRef(0)
  const publish = useCallback((data: SessionSpending) => {
    if (session !== boundSession.current) return
    generation.current++
    setSnapshot({ session, data })
  }, [session])
  useEffect(() => {
    if (!session) return
    const id = ++generation.current
    void api.sessionSpending(session).then(data => {
      if (id === generation.current) setSnapshot({ session, data })
    }).catch(() => { /* Older sidecars have no spending controls. */ })
    return () => { generation.current++ }
  }, [session, connected, tick])
  return useMemo(() => {
    if (!session) return undefined
    const label = current?.limit ? t('spending.badge', { n: Math.floor(current.total / current.limit * 100) }) : undefined
    return { label, details: <SpendingPanel key={session} session={session} publish={publish} /> }
  }, [session, current, publish, t])
}

export function SpendingPanel({ session, publish }: { session: string; publish: (data: SessionSpending) => void }) {
  const { t } = useTranslation()
  const [data, setData] = useState<SessionSpending>()
  const [draft, setDraft] = useState<string>()
  const [retry, setRetry] = useState(0)
  const [saving, setSaving] = useState(false)
  const [failed, setFailed] = useState(false)
  const [saveFailed, setSaveFailed] = useState(false)
  const tick = useAppSelector(s => s.chat.tokenSnapshot)
  const running = useAppSelector(s => s.chat.isRunning)
  const generation = useRef(0)
  useEffect(() => {
    const id = ++generation.current
    if (!saving) {
      void api.sessionSpending(session, true).then(result => {
        if (generation.current !== id) return
        setData(result)
        setFailed(false)
        publish(result)
      }, () => { if (generation.current === id) setFailed(true) })
    }
    return () => { generation.current++ }
  }, [session, tick, running, retry, saving, publish])

  const input = draft ?? String(data?.limit ?? 0)
  const valid = /^\d+$/.test(input) && Number.isSafeInteger(Number(input))
  async function save() {
    if (!valid || saving) return
    setSaving(true)
    setSaveFailed(false)
    try {
      const result = await api.setSessionLimit(session, Number(input))
      setDraft(undefined)
      setData(result)
      publish(result)
    } catch {
      setSaveFailed(true)
    } finally {
      setSaving(false)
    }
  }
  return (
    <section className="mt-3 space-y-1.5 border-t border-[var(--color-border)] pt-2 text-[11px] text-[var(--color-foreground)]">
      {failed && <button type="button" className="text-[var(--color-error-fg)]" onClick={() => setRetry(n => n + 1)}>{t('spending.unavailable')} · {t('common.retry')}</button>}
      {data && (
        <>
          <div className="flex flex-wrap items-center justify-between gap-x-2 font-semibold">
            {t('spending.total')}
            <span className="font-mono">{data.total.toLocaleString()}{data.limit > 0 && ' / ' + data.limit.toLocaleString()}</span>
          </div>
          <SpendingTotals data={data} />
          {data.reserved > 0 && <p>{t('spending.reserved')} {data.reserved.toLocaleString()}</p>}
          {data.limit > 0 && (data.total >= data.limit || !!data.shortfall) && (
            <p role="status" className="text-[var(--color-warning-fg)]">
              {t('spending.blocked')}{data.total > data.limit && ' +' + (data.total - data.limit).toLocaleString()}
            </p>
          )}
          <details>
            <summary className="cursor-pointer text-[var(--color-primary)]">{t('spending.limit')}</summary>
            {saveFailed && <p role="alert" className="text-[var(--color-error-fg)]">{t('spending.unavailable')}</p>}
            <p className="my-1 text-[var(--color-muted-foreground)]">{t('spending.hint')}</p>
            <div className="flex items-center gap-1">
              <input aria-label={t('spending.limit')} inputMode="numeric" value={input}
                disabled={saving} aria-invalid={!valid} onChange={e => setDraft(e.target.value)}
                className="min-w-0 flex-1 rounded-[var(--radius-sm)] border border-[var(--color-border)] bg-[var(--color-muted)] px-2 py-1 font-mono" />
              <button type="button" onClick={() => void save()} disabled={!valid || saving || (!data.unavailable && Number(input) === data.limit)}
                className="rounded-[var(--radius-sm)] border border-[var(--color-border)] px-2 py-1 text-[var(--color-primary)] disabled:opacity-50">{t('common.save')}</button>
            </div>
          </details>
          {!!data.recent?.length && (
            <details>
              <summary className="cursor-pointer">{t('spending.recent', { n: data.recent.length })}</summary>
              {[...data.recent].reverse().map((item, index) => (
                <div key={item.call_id ?? index} className="space-y-0.5 break-words border-b border-[var(--color-border)] py-1.5 last:border-b-0">
                  <div className="flex flex-wrap justify-between gap-x-1">
                    <span>{t('spending.' + (item.source ?? 'legacy'))} {item.worker?.slice(-5)} {(item.attempt ?? 0) > 1 && t('spending.attempt', { n: item.attempt })}</span>
                    <span className="font-mono">{item.basis === 'unknown' ? '—' : item.total.toLocaleString()} · {item.usd == null ? '—' : usd(item.usd)}</span>
                  </div>
                  <p className="break-all text-[var(--color-muted-foreground)]">{item.provider && item.provider + '/'}{item.model} · {new Date(item.ts * 1000).toLocaleTimeString()}</p>
                  <p>{t('spending.' + (item.basis ?? 'reported'))}
                    {item.status && item.status !== 'ok' && ' · ' + t('spending.' + item.status)}
                    {item.basis !== 'unknown' && <> · {t('contextCapacity.input')} {item.prompt} · {t('contextCapacity.output')} {item.completion}</>}
                    {!!item.cached && <> · {t('contextCapacity.cached')} {item.cached}</>}
                    {!!item.cache_write && <> · {t('contextCapacity.cacheWrite')} {item.cache_write}</>}
                  </p>
                  {!!item.reserved && <p className="text-[var(--color-muted-foreground)]">{t('spending.reserved')} {item.reserved.toLocaleString()}</p>}
                </div>
              ))}
            </details>
          )}
        </>
      )}
    </section>
  )
}
