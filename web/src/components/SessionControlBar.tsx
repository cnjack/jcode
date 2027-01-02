import { useEffect, useSyncExternalStore } from 'react'
import { ComputerDesktopIcon, ExclamationTriangleIcon } from '@heroicons/react/24/outline'
import { useTranslation } from 'react-i18next'
import { sessionControls as controls, type ControlAction } from '../lib/sessionControl'
import { outbox } from '../app/outbox'
import { useAppSelector } from '../app/hooks'

// Keep handoff requests, replay gaps and recovery actions in the full bar.
// Only the normal controller status belongs in the desktop title row.
function compactControl(id: string) {
  const view = controls.view(id)
  return controls.available() && view?.state === 'controller' && controls.canWrite(id) && !view.request_id && !controls.gap(id)
    ? view : undefined
}

export function DesktopControlStatus({ id }: { id: string }) {
  const { t } = useTranslation()
  useSyncExternalStore(controls.subscribe, controls.version)
  const view = compactControl(id)
  if (!view) return null
  const last = controls.activity(id)
  const details = [view.host, view.directory, last && new Date(last).toLocaleTimeString()].filter(Boolean).join(' · ')
  return (
    <span data-session-control data-control={view.state} title={details} aria-label={t('handoff.title')}
      className="pointer-events-auto flex shrink-0 items-center gap-1.5 px-1 text-xs text-[var(--color-muted-foreground)]">
      <ComputerDesktopIcon className="h-3.5 w-3.5" />
      {t('handoff.you')}
    </span>
  )
}

export function SessionControlBar({ id, visible, desktop }: { id: string; visible: boolean; desktop?: boolean }) {
  const { t } = useTranslation()
  const connected = useAppSelector(s => s.session.wsConnected)
  useSyncExternalStore(controls.subscribe, controls.version)
  const view = controls.view(id)
  const state = view?.state
  useEffect(() => {
    if (view?.epoch) outbox.wake(id)
  }, [id, state, view?.epoch])
  useEffect(() => {
    controls.focus(id)
    if (!id) return
    const refresh = () => void controls.refresh(id)
    const checkConnection = () => controls.invalidate(id)
    const onVisible = () => {
      if (document.visibilityState !== 'hidden') checkConnection()
    }
    const tick = () => {
      const current = controls.view(id)
      if (current?.state === 'controller') {
        void controls.refresh(id, 'renew')
      } else if (current?.state === 'expired') {
        // A writer or a pending handoff may have delayed the original window's recovery.
        onVisible()
      } else if (!current || current.state === 'unavailable' || current.state === 'waiting' ||
        current.expires_at <= Date.now()) refresh()
    }
    const timer = setInterval(tick, 25000)
    window.addEventListener('focus', checkConnection)
    window.addEventListener('online', checkConnection)
    window.addEventListener('offline', checkConnection)
    window.addEventListener('pageshow', onVisible)
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      clearInterval(timer)
      window.removeEventListener('focus', checkConnection)
      window.removeEventListener('online', checkConnection)
      window.removeEventListener('offline', checkConnection)
      window.removeEventListener('pageshow', onVisible)
      document.removeEventListener('visibilitychange', onVisible)
      controls.focus('')
    }
  }, [id, connected])
  useEffect(() => {
    if (!view || state === 'unavailable' || state === 'expired') return
    const next = Math.min(view.request_until || Infinity, view.expires_at)
    const timer = setTimeout(() => void controls.refresh(id), Math.max(1000, next - Date.now() + 200))
    return () => clearTimeout(timer)
  }, [view, id, state])
  const drafting = controls.draftOnly(id)
  if (!visible || !id || (desktop && compactControl(id)) || (drafting && !controls.gap(id))) return null
  const button = (action: ControlAction, primary = false) => (
    <button type="button" disabled={controls.isBusy(id)} onClick={() => void controls.refresh(id, action)}
      className={'rounded-[var(--radius-md)] border border-[var(--color-border)] px-3 py-1.5 font-medium disabled:opacity-60 ' +
        (primary ? 'bg-[var(--color-foreground)] text-[var(--color-background)]' : 'bg-[var(--color-background)] text-[var(--color-foreground)] hover:bg-[var(--color-muted)]')}>
      {t('handoff.' + action)}
    </button>
  )
  const last = controls.activity(id)
  const path = [view?.host, view?.directory].filter(Boolean).join(' · ')
  const owner = view?.owner
  const body = !controls.available() ? t('handoff.unsupported')
    : !state ? t('handoff.loading')
    : view.request_id ? t('handoff.pending', { name: view.requester })
    : state !== 'controller' ? t('handoff.' + state) : ''
  return (
    <section data-session-control data-control={state} aria-label={t('handoff.title')} className="relative z-[3] shrink-0 text-xs">
      {!drafting && <div className="mx-auto flex h-10 min-w-0 max-w-4xl items-center justify-center gap-2 pl-5 pr-28 pt-1 text-[var(--color-muted-foreground)] max-[899px]:pl-32 max-[359px]:gap-1">
        <ComputerDesktopIcon className="h-3.5 w-3.5 shrink-0 max-[420px]:hidden" />
        <span className="min-w-0 truncate" title={path}>{path}</span>
        {owner && <span className="shrink-0 font-medium text-[var(--color-foreground)]" title={t('handoff.title')}>{state === 'controller' ? t('handoff.you') : owner}</span>}
        {last && <time className="hidden shrink-0 md:inline" title={t('handoff.progress')} dateTime={new Date(last).toISOString()}>{new Date(last).toLocaleTimeString()}</time>}
      </div>}
      {!drafting && body && <div role="status" className="mx-auto flex max-w-4xl flex-wrap items-center gap-2 px-5 pb-2">
        <span className="min-w-0 flex-1 basis-48 text-[var(--color-foreground)]">{body}</span>
        {view?.request_id && <>{button('deny')}{button('allow', true)}</>}
        {(state === 'observer' || state === 'denied') && button('request')}
        {state === 'expired' && button('recover', true)}
        {state === 'unavailable' && button('join')}
      </div>}
      {controls.gap(id) && <div role="status" className="mx-auto flex max-w-4xl items-center gap-2 px-5 pb-2 text-[var(--color-foreground)]">
        <ExclamationTriangleIcon className="h-4 w-4 shrink-0" />
        <span>{t('handoff.gap')}</span>
        <button className="ml-auto underline" onClick={() => controls.dismissGap(id)}>{t('handoff.dismiss')}</button>
      </div>}
    </section>
  )
}
