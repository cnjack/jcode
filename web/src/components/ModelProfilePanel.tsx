import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowPathIcon, XMarkIcon } from '@heroicons/react/24/outline'
import { useTranslation } from 'react-i18next'
import { useAppSelector } from '../app/hooks'
import { api } from '../lib/api'
import { followingRoles, roleRef, type ModelProfile } from '../lib/modelProfile'

const muted = 'text-[var(--color-muted-foreground)]'
const line = 'border-t border-[var(--color-border)]'
const button = 'inline-flex shrink-0 items-center justify-center gap-1 rounded-[var(--radius-md)] border border-[var(--color-border)] px-2.5 py-1.5 text-xs hover:bg-[var(--color-muted)] disabled:opacity-50'
const field = 'w-full min-w-0 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-background)] px-2.5 py-2 text-xs text-[var(--color-foreground)]'

export function ModelProfilePanel({ session, select, close }: {
  session: string
  select: (provider: string, model: string) => Promise<void>
  close: () => void
}) {
  const { t } = useTranslation()
  const text = (key: string) => t('modelProfile.' + key)
  const label = (key: string) => key.startsWith('agent/') ? key.slice(6) : text(key === 'title' ? 'titleRole' : key)
  const modal = useRef<HTMLDialogElement>(null)
  const [profile, setProfile] = useState<ModelProfile>()
  const [failed, setFailed] = useState(false)
  const [busy, setBusy] = useState(false)
  const [target, setTarget] = useState('')
  const [filter, setFilter] = useState('')
  const [change, setChange] = useState<{ name: string; disable: boolean }>()
  const confirm = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (change) confirm.current?.scrollIntoView?.({ block: 'nearest' })
  }, [change])
  const running = useAppSelector(s => s.chat.isRunning)
  const providers = useAppSelector(s => s.model.providers)
  const generation = useRef(0)
  const refresh = useCallback(async () => {
    const current = ++generation.current
    setFailed(false)
    setTarget('')
    setChange(undefined)
    try {
      const result = await api.modelProfile(session)
      if (current === generation.current) setProfile(result)
    } catch {
      if (current === generation.current) setFailed(true)
    }
  }, [session])
  useEffect(() => {
    const el = modal.current
    el?.showModal?.()
    void refresh()
    return () => { generation.current++; el?.close?.() }
  }, [refresh])
  const apply = async () => {
    if (!profile || !change || busy || running) return
    setBusy(true)
    try {
      await api.restrictTool(session, profile.revision, change.name, change.disable)
      await refresh()
    } catch { setFailed(true) }
    finally { setBusy(false) }
  }
  const current = profile?.roles[0]
  const follows = profile ? followingRoles(profile) : []
  const options = providers.flatMap(p => p.models.filter(m => m.enabled && m.tool_call && (m.output_modalities?.includes('text') ?? true))
    .map(m => ({ provider: p.id, model: m.id, id: p.id + '/' + m.id, context: m.context_limit })))
  const next = options.find(o => o.id === target)
  const blocked = profile?.disabled ?? []
  const listed = [...blocked.map(name => ({ name, source: '', exposure: 'disabled', approval: '' })), ...profile?.tools ?? []]
    .filter(row => row.name.toLowerCase().includes(filter.trim().toLowerCase()))
  const exceptions = profile?.roles.filter(row => row.source !== 'main') ?? []
  const readonly = running || busy || failed || profile?.stale
  return (
    <dialog ref={modal} aria-label={text('title')} onCancel={close}
      className="m-auto max-h-[88dvh] w-[min(94vw,40rem)] max-w-none overflow-auto rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] p-0 text-[var(--color-foreground)] shadow-[var(--shadow-lg)] backdrop:bg-[color-mix(in_srgb,var(--color-background)_65%,transparent)]">
      <div className="sticky top-0 z-10 flex items-center gap-2 border-b border-[var(--color-border)] bg-[var(--color-surface)] px-4 py-3">
        <h2 className="flex-1 text-sm font-semibold">{text('title')}</h2>
        <button type="button" className={button} aria-label={text('refresh')} disabled={busy} onClick={() => void refresh()}><ArrowPathIcon className="h-4 w-4" /></button>
        <button type="button" className={button} aria-label={text('close')} onClick={close}><XMarkIcon className="h-4 w-4" /></button>
      </div>
      <div className="grid min-w-0 gap-3 p-4 text-xs">
        {(failed || profile?.stale) && <p role="alert">{text('failed')}</p>}
        {!profile && !failed && <p role="status">{text('loading')}</p>}
        {profile && current && <>
          <section className="min-w-0">
            <div className={muted}>{text('main')} · {profile.mode} · v{profile.version}.{profile.revision}</div>
            <div className="my-1 break-all text-base font-semibold">{roleRef(current)}</div>
            <p className={muted}>{[current.context && text('context'),current.context?.toLocaleString(), current.effort].filter(Boolean).join(' · ')}</p>
            <p className="mt-2 break-words">{text('follows')} · {follows.map(r => label(r.role)).join(', ')}</p>
          </section>
          <details className="min-w-0">
            <summary className="cursor-pointer font-medium">{text('preview')}</summary>
            <select className={field + ' mt-2'} aria-label={text('preview')} value={target} onChange={e => setTarget(e.target.value)}>
              <option value="">{options.some(o => o.id !== roleRef(current)) ? text('choose') : text('empty')}</option>
              {options.filter(o => o.id !== roleRef(current)).map(o => <option key={o.id} value={o.id}>{o.id}</option>)}
            </select>
            {next && <div className="mt-2 grid min-w-0 gap-2">
              <p className="break-all">{roleRef(current)} → {next.id}</p>
              <p className={muted}>{text('changes')} · {[current,...follows].map(r => label(r.role)).join(', ')}{next.context ? ' · ' + next.context.toLocaleString() : ''}</p>
              <button type="button" className={button} disabled={readonly} onClick={() => { close(); void select(next.provider, next.model) }}>{text('switch')}</button>
            </div>}
          </details>
          <section className="min-w-0">
            <h3 className="mb-2 font-medium">{text('exceptions')}</h3>
            {exceptions.map(r => <div key={r.role} className={line + ' grid grid-cols-[minmax(0,1fr)_minmax(0,2fr)] gap-2 py-2'}>
              <span className="break-words">{label(r.role)}</span>
              <div className="min-w-0 text-right">
                {roleRef(r) && <div className="break-all">{roleRef(r)}</div>}
                <span className={muted}>{[r.source === 'small' && text('small'), r.source === 'startup' && text('startup'), r.role === 'review' && text('auto'), text(r.status), r.context?.toLocaleString(), r.effort].filter(Boolean).join(' · ')}</span>
                {r.status === 'missing' && <p>{text('repair')}</p>}
              </div>
            </div>)}
            <p className={muted}>{text('note')}</p>
          </section>
          <details className={line + ' min-w-0 pt-3'}>
            <summary className="cursor-pointer font-medium">{text('tools')} · {profile.tools.length} / {text('disabled')} {blocked.length}</summary>
            <p className={muted + ' my-2'}>{text('scope')}</p>
            {running && <p>{text('idle')}</p>}
            <input className={field} type="search" placeholder={text('search')} aria-label={text('search')} value={filter} onChange={e => setFilter(e.target.value)} />
            {listed.map(row => <div key={row.name} className={line + ' mt-1 flex flex-wrap items-center gap-2 py-2'}>
              <div className="min-w-0 flex-1 break-all">
                <code>{row.name}</code>
                <div className={muted}>{[text(row.exposure), row.source, row.approval].filter(Boolean).join(' · ')}</div>
              </div>
              {change?.name === row.name ? <div ref={confirm} className="flex w-full items-center justify-end gap-2 break-all">
                <span className="flex-1">{text(change.disable ? 'disable' : 'enable')} {row.name}?</span>
                <button type="button" className={button} disabled={busy} onClick={() => setChange(undefined)}>{text('cancel')}</button>
                <button type="button" className={button} disabled={readonly} onClick={() => void apply()}>{text('save')}</button>
              </div> : <button type="button" className={button} disabled={readonly} onClick={() => setChange({ name: row.name, disable: row.exposure !== 'disabled' })}>{text(row.exposure === 'disabled' ? 'enable' : 'disable')}</button>}
            </div>)}
          </details>
        </>}
      </div>
    </dialog>
  )
}
