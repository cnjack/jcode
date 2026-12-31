import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useTranslation } from 'react-i18next'
import { ArrowLeftIcon, ArrowTopRightOnSquareIcon, ArrowUturnLeftIcon, ChevronLeftIcon, ChevronRightIcon, ClockIcon, MagnifyingGlassIcon, XMarkIcon } from '@heroicons/react/24/outline'
import { useAppDispatch, useAppSelector } from '../app/hooks'
import { outbox } from '../app/outbox'
import { openConversation, startSessionBranch, store, uiActions } from '../app/store'
import { api } from '../lib/api'
import type { Citation, Excerpt, HistoryPage } from '../lib/types'

interface Props { sid: string; scope: string; staged?: Citation }
type Lookup = Parameters<typeof api.sessionExcerpt>[1]
const quiet = 'text-[var(--color-muted-foreground)]'
const control = 'inline-flex min-h-8 items-center justify-center gap-1.5 rounded-[var(--radius-md)] px-2 py-1 text-xs hover:bg-[var(--color-muted)] disabled:opacity-50'
const clock = (value: string) => value && !Number.isNaN(Date.parse(value)) ? new Date(value).toLocaleString() : ''
const entryKey = (r: Citation) => [r.session, r.entry, r.start, r.end, r.version].join('/')

// Textareas normalize CRLF to LF and index UTF-16 units. The transcript
// retains its original line endings and addresses Unicode code points.
function selection(item: Excerpt, el: HTMLTextAreaElement) {
  if (el.selectionStart === el.selectionEnd) return undefined
  const offset = (limit: number) => {
    let at = 0, runes = item.citation.start
    for (const token of item.text.matchAll(/\r\n|[\s\S]/gu)) {
      if (at >= limit) break
      at += token[0] === '\r\n' ? 1 : token[0].length
      runes += token[0] === '\r\n' ? 2 : 1
    }
    return runes
  }
  return { ...item.citation, start: offset(el.selectionStart), end: offset(el.selectionEnd) }
}

export function SessionSources({ sid, scope, staged }: Props) {
  const { t } = useTranslation()
  const dispatch = useAppDispatch()
  const open = useAppSelector(s => !!sid && s.ui.historyFor === sid)
  const inspected = useAppSelector(s => s.ui.sourcePreview)
  const [label, setLabel] = useState<{ key: string; title?: string }>()
  useEffect(() => {
    if (!staged || !scope) return
    let live = true
    const key = entryKey(staged)
    void api.sessionExcerpt(sid, { citation: staged }).then(
      item => { if (live) setLabel({ key, title: item.title || t('historySource.entry', { n: staged.entry }) }) },
      () => { if (live) setLabel({ key }) },
    )
    return () => { live = false }
  }, [scope, sid, staged, t])
  useEffect(() => () => {
    if (store.getState().ui.historyFor === sid) dispatch(uiActions.showHistory(''))
  }, [sid, dispatch])
  if (!sid || !scope) return null
  const current = staged && label?.key === entryKey(staged) ? label : undefined
  return <>
    {staged && (
      <div className={'mb-1 flex min-w-0 items-center gap-1 text-xs ' + quiet}>
        <button type="button" className={control + ' min-w-0'} onClick={() => {
          dispatch(uiActions.inspectHistory({ sid, citation: staged }))
        }}>
          <ClockIcon className="h-3.5 w-3.5 shrink-0" />
          <span className="truncate">{current ? current.title || t('historySource.stale') : t('historySource.entry', { n: staged.entry })}</span>
        </button>
        <button type="button" aria-label={t('historySource.remove')} className={control} onClick={() => void outbox.stage(sid, undefined, scope, staged)}>
          <XMarkIcon className="h-4 w-4" />
        </button>
      </div>
    )}
    {open && createPortal(<SourceDialog sid={sid} scope={scope} staged={staged} initial={inspected}
      close={() => dispatch(uiActions.showHistory(''))} />, document.body)}
  </>
}

function SourceDialog({ sid, scope, staged, initial, close }: Props & { initial?: Citation; close: () => void }) {
  const { t } = useTranslation()
  const dispatch = useAppDispatch()
  const dialog = useRef<HTMLDialogElement>(null)
  const generation = useRef(0)
  const [query, setQuery] = useState('')
  const [page, setPage] = useState<HistoryPage>()
  const [item, setItem] = useState<Excerpt>()
  const [range, setRange] = useState<Citation>()
  const textArea = useRef<HTMLTextAreaElement>(null)
  useEffect(() => {
    const node = textArea.current
    if (!node || !item) return
    const update = () => setRange(selection(item, node))
    node.addEventListener('select', update)
    return () => node.removeEventListener('select', update)
  }, [item])
  const [busy, setBusy] = useState(false)
  const [problem, setProblem] = useState('')
  const canBranch = useAppSelector(s => s.session.workspaceKind !== 'scratch' && !!s.session.projectPath)
  const timeline = useAppSelector(s => s.chat.timeline)
  const prior = useMemo(() => {
    const links = new Map<string, Citation>()
    for (const row of timeline) {
      if (row.kind !== 'message' || row.data.role !== 'user') continue
      for (const src of row.data.sources ?? []) {
        const value = (src as { citation?: Citation }).citation
        if (value && value.session !== sid && !links.has(entryKey(value))) links.set(entryKey(value), value)
      }
    }
    return Array.from(links.values()).reverse()
  }, [sid, timeline])
  const origin = prior.find(src => src.branch)
  const targets = useAppSelector(s => s.session.tasks)
  const valid = () => store.getState().session.currentSessionId === sid && outbox.getSnapshot().scope === scope
  const search = useCallback(async (text: string, cursor?: string) => {
    const run = ++generation.current
    setBusy(true)
    setProblem('')
    if (!cursor) setPage(undefined)
    try {
      const next = await api.sessionSearch(sid, text, cursor)
      if (generation.current !== run) return
      setPage(old => {
        if (!old || !cursor) return next
        const seen = new Set(old.hits.map(hit => hit.session))
        return { ...next, hits: [...old.hits, ...next.hits.filter(h => !seen.has(h.session))],
          examined: (old.examined ?? 0) + (next.examined ?? 0), skipped: (old.skipped ?? 0) + (next.skipped ?? 0) }
      })
    } catch {
      if (generation.current === run) setProblem('unavailable')
    } finally {
      if (generation.current === run) setBusy(false)
    }
  }, [sid])

  const preview = useCallback(async (lookup: Lookup) => {
    const run = ++generation.current
    setBusy(true)
    setProblem('')
    try {
      const result = await api.sessionExcerpt(sid, lookup)
      if (generation.current === run) { setItem(result); setRange(undefined) }
    } catch {
      if (generation.current === run) { setProblem('stale'); setItem(undefined) }
    } finally {
      if (generation.current === run) setBusy(false)
    }
  }, [sid])

  useEffect(() => {
    const node = dialog.current
    node?.showModal()
    if (initial) void preview({ citation: initial })
    else void search('')
    return () => { generation.current++; node?.close() }
  }, [initial, preview, search])

  const selected = range ?? item?.citation
  async function choose(destination: 'attach' | 'open' | 'branch' | 'return') {
    if (!selected || !valid() || busy) return
    const run = ++generation.current
    const source = textArea.current && item ? selection(item, textArea.current) ?? item.citation : selected
    setBusy(true)
    setProblem('')
    try {
      // Revalidate even if the preview is still on screen.
      await api.sessionExcerpt(sid, { citation: source })
      const parent = destination === 'return' ? origin : undefined
      if (destination === 'return' && !parent) throw new Error()
      if (parent) await api.sessionExcerpt(sid, { citation: parent })
      if (!valid() || generation.current !== run) return
      if (destination === 'attach') {
        const next = { ...source, branch: !!staged?.branch && source.session === staged.session }
        if (!await outbox.stage(sid, next, scope, staged)) { setProblem('changed'); return }
        if (valid() && generation.current === run) close()
        return
      }
      const state = store.getState().session
      const project = state.projectPath
      let target = parent?.session ?? source.session
      if (parent && outbox.getSnapshot().queues.get(target)?.staged) { setProblem('changed'); return }
      if (destination === 'branch') {
        target = await dispatch(startSessionBranch(sid)).unwrap() ?? ''
      } else {
        if (target === sid) { close(); return }
        await dispatch(openConversation({ uuid: target, project, workspaceKind: state.workspaceKind })).unwrap()
      }
      const current = store.getState().session
      if (!target || target === sid || current.currentSessionId !== target || current.projectPath !== project || outbox.getSnapshot().scope !== scope) throw new Error()
      if (destination !== 'open' && !await outbox.stage(target, { ...source, branch: destination === 'branch' }, scope)) throw new Error()
      if (store.getState().ui.historyFor === sid) close()
    } catch {
      if (generation.current === run) setProblem('stale')
    } finally {
      if (generation.current === run) setBusy(false)
    }
  }
  function back() {
    generation.current++
    setBusy(false)
    setItem(undefined)
    setRange(undefined)
    setProblem('')
    if (!page) void search(query)
  }
  const ref = item?.citation
  const title = (session: string) => targets.find(t => t.uuid === session && !t.archived)?.title || t('historySource.untitled')
  return (
    <dialog ref={dialog} aria-labelledby="source-title" onCancel={e => { e.preventDefault(); close() }}
      className="m-auto w-[min(38rem,94vw)] overflow-hidden rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] p-0 text-[var(--color-foreground)] shadow-[var(--shadow-lg)] backdrop:bg-[var(--backdrop)]">
      <div className="flex max-h-[84dvh] min-h-0 flex-col">
        <header className="flex shrink-0 items-center gap-2 px-4 py-3">
          {item && <button type="button" className={control} aria-label={t('historySource.back')} onClick={back}><ArrowLeftIcon className="h-4 w-4" /></button>}
          <h2 id="source-title" className="min-w-0 flex-1 truncate text-sm font-semibold">{item ? item.title || t('historySource.untitled') : t('historySource.search')}</h2>
          <button type="button" className={control} aria-label={t('common.close')} onClick={close}><XMarkIcon className="h-4 w-4" /></button>
        </header>
        {problem && <p role="alert" className="px-4 pb-2 text-xs text-[var(--color-error-fg)]">{t('historySource.' + problem)}</p>}
        {item && ref ? <>
          <div className={'flex flex-wrap items-center justify-between gap-1 px-4 text-xs ' + quiet}>
            <span>{t('historySource.' + item.role)} · {clock(item.timestamp)} · #{ref.entry}</span>
            <div className="flex gap-1">
              {([['previous', item.previous], ['next', item.next]] as const).map(([name, n]) => (
                <button type="button" key={name} className={control} aria-label={t('historySource.' + name)} disabled={!n || busy}
                  onClick={() => void preview({ session: ref.session, entry: n })}>
                  {name === 'previous' ? <ChevronLeftIcon className="h-4 w-4" /> : <ChevronRightIcon className="h-4 w-4" />}
                </button>
              ))}
            </div>
          </div>
          <div className="min-h-0 overflow-y-auto px-4 pb-3">
            <textarea ref={textArea} readOnly aria-label={t('historySource.preview')} value={item.text} key={entryKey(ref)}
              className="my-2 h-[min(33vh,17rem)] w-full resize-none rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-muted)] px-3 py-2 text-sm leading-relaxed"
              onSelect={event => setRange(selection(item, event.currentTarget))} />
            <div className={'flex flex-wrap items-center gap-1 text-xs ' + quiet}>
              <span>{range ? t('historySource.selected', { n: range.end - range.start }) : t('historySource.select')}</span>
              {ref.start > 0 && <button className={control} disabled={busy} onClick={() => void preview({ session: ref.session, entry: ref.entry, offset: Math.max(0, ref.start - 1600) })}>{t('historySource.before')}</button>}
              {ref.end < item.characters && <button className={control} disabled={busy} onClick={() => void preview({ session: ref.session, entry: ref.entry, offset: ref.end })}>{t('historySource.after')}</button>}
            </div>
          </div>
          <footer className="flex shrink-0 flex-wrap items-center gap-1 border-t border-[var(--color-border)] p-3">
            {ref.session !== sid && <button className={control} disabled={busy} onClick={() => void choose('open')}><ArrowTopRightOnSquareIcon className="h-4 w-4" />{t('historySource.open')}</button>}
            {canBranch && <button className={control} disabled={busy} onClick={() => void choose('branch')}>{t('historySource.branch')}</button>}
            {ref.session === sid && origin && <button className={control + ' max-w-full'} disabled={busy} title={title(origin.session)} onClick={() => void choose('return')}><ArrowUturnLeftIcon className="h-4 w-4" />{t('historySource.return')}<span className="max-w-32 truncate">{title(origin.session)}</span></button>}
            <button className="ml-auto min-h-8 rounded-[var(--radius-md)] bg-[var(--color-primary)] px-3 py-1.5 text-xs font-medium text-[var(--color-on-primary)] disabled:opacity-50" disabled={busy} onClick={() => void choose('attach')}>{t(staged ? 'historySource.replace' : 'historySource.attach')}</button>
          </footer>
        </> : <>
          <form className="mx-4 flex shrink-0 items-center gap-2 rounded-[var(--radius-md)] border border-[var(--color-border)] px-3 focus-within:border-[var(--color-primary)]" onSubmit={e => { e.preventDefault(); void search(query.trim()) }}>
            <MagnifyingGlassIcon className={'h-4 w-4 shrink-0 ' + quiet} />
            <input autoFocus maxLength={512} value={query} aria-label={t('historySource.search')} placeholder={t('historySource.placeholder')} onChange={e => {
              generation.current++
              setQuery(e.target.value); setPage(undefined); setBusy(false); setProblem('')
            }} className="min-w-0 flex-1 bg-transparent py-2 text-sm outline-none" />
            <button type="submit" className={control + ' text-[var(--color-primary)]'}>{t('historySource.find')}</button>
          </form>
          <div className="min-h-0 overflow-y-auto px-3 pb-3 pt-2">
            {!query && prior.length > 0 && <div className="mb-2 border-b border-[var(--color-border)] pb-2">
              <p className={'px-2 py-1 text-xs ' + quiet}>{t('historySource.linked')}</p>
              {prior.slice(0, 5).map(src => <button key={entryKey(src)} className={control + ' max-w-full'} onClick={() => void preview({ citation: src })}>
                <ClockIcon className="h-3.5 w-3.5 shrink-0" /><span className="truncate">{title(src.session)} · #{src.entry}</span>
              </button>)}
            </div>}
            {busy && <div role="status" className={'p-2 text-xs ' + quiet}>{t('historySource.loading')}</div>}
            {page && <div role="status" className={'p-2 text-xs ' + quiet}>
              {page.examined != null ? t('historySource.coverage', { n: page.examined, total: page.eligible }) : t('historySource.recent')}
              {!!page.skipped && ' · ' + t('historySource.skipped', { n: page.skipped })}
              {page.timed_out && ' · ' + t('historySource.timedOut')}
            </div>}
            {page?.hits.map(hit => (
              <button type="button" key={hit.session} className="block w-full rounded-[var(--radius-md)] p-2 text-left hover:bg-[var(--color-muted)] focus-visible:bg-[var(--color-muted)]" disabled={busy}
                onClick={() => void preview({ session: hit.session, entry: hit.entry, offset: hit.offset })}>
                <span className="block truncate text-sm font-medium">{hit.title || t('historySource.untitled')}</span>
                {hit.snippet && <span className="mt-1 line-clamp-2 break-words text-xs">{hit.snippet}</span>}
                <span className={'mt-1 flex flex-wrap items-center gap-1 text-[11px] ' + quiet}>
                  {hit.session === sid && t('historySource.current') + ' · '}{clock(hit.updated)} · {hit.session.slice(-6)}{hit.entry > 0 && ' · #' + hit.entry}
                </span>
              </button>
            ))}
            {page && !busy && !page.hits.length && <p className={'px-2 py-3 text-sm ' + quiet}>{t(page.timed_out || page.next || page.skipped ? 'historySource.partial' : 'historySource.empty')}</p>}
            {page?.next && <button className={control + ' w-full text-[var(--color-primary)]'} disabled={busy} onClick={() => void search(query.trim(), page.next)}>{t('historySource.more')}</button>}
          </div>
        </>}
      </div>
    </dialog>
  )
}
