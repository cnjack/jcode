import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'
import { ArrowPathIcon, ChevronLeftIcon, ChevronRightIcon, PencilIcon, XMarkIcon } from '@heroicons/react/24/outline'
import { outbox } from '../app/outbox'
import { useAppSelector } from '../app/hooks'
import { api } from '../lib/api'
import { checkState, makeAnchor, matchesReview, patchLines, reviewMessage } from '../lib/review'
import type { Anchor, LineNote, ReviewSnapshot } from '../lib/review'

const muted = 'text-[var(--color-muted-foreground)]'
const control = 'inline-flex items-center justify-center gap-1 rounded-[var(--radius-md)] px-2 py-1.5 text-xs hover:bg-[var(--color-muted)] disabled:opacity-40'
const primary = control + ' bg-[var(--color-primary)] text-[var(--color-primary-foreground)] hover:bg-[var(--color-primary)]'
const field = 'w-full min-w-0 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-background)] px-2 py-1.5 text-xs'
const pageSize = 250
const empty: LineNote[] = []

function location(anchor: Anchor) {
  return anchor.path + (anchor.next ? ' +' + anchor.next : ' −' + anchor.old)
}

function Checks({ snap }: { snap: ReviewSnapshot }) {
  const { t } = useTranslation()
  return (
    <details className="border-b border-[var(--color-border)] px-3 py-2">
      <summary className="cursor-pointer">
        {t('review.checks')} · {snap.checks.length ? t('review.' + checkState(snap.checks[snap.checks.length - 1], snap.revision)) : t('review.none')}
      </summary>
      <p className={muted + ' mt-2'}>{t('review.checkInfo')}</p>
      {[...snap.checks].reverse().map(check => {
        const state = checkState(check, snap.revision)
        return <div key={check.completed} className="mt-2 space-y-0.5 [overflow-wrap:anywhere]">
          <code>{check.command}</code>
          <div className={state === 'passed' ? 'text-[var(--color-success-fg)]' : state === 'failed' ? 'text-[var(--color-error-fg)]' : muted}>
            {t('review.' + state)} · {check.exit_code} · {check.before.slice(0, 8)}
          </div>
          <time dateTime={check.completed} className={muted}>{new Date(check.completed).toLocaleString()}</time>
        </div>
      })}
      {snap.diff_check && <p className="mt-2">{t('worktree.checked')} · {t(snap.diff_check === snap.revision ? 'worktree.current' : 'worktree.stale')}</p>}
      {snap.reviewed && <p>{t('worktree.reviewed')} · {t(snap.reviewed === snap.revision ? 'worktree.current' : 'worktree.stale')}</p>}
    </details>
  )
}

interface Props { sid: string; readOnly: boolean; back: () => void }

export function ReviewPane(props: Props) {
  // A reconnect under another installation/account must drop in-flight edits.
  const scope = useSyncExternalStore(outbox.subscribe, () => outbox.getSnapshot().scope)
  return <SessionReview key={JSON.stringify([props.sid, scope, props.readOnly])} {...props} />
}

function SessionReview({ sid, readOnly, back }: Props) {
  const { t } = useTranslation()
  const { scope, queues } = useSyncExternalStore(outbox.subscribe, outbox.getSnapshot)
  const queue = queues.get(sid)
  const notes = queue?.notes ?? empty
  const running = useAppSelector(s => s.chat.isRunning)
  const [snapshot, setSnapshot] = useState<ReviewSnapshot>()
  const [path, setPath] = useState('')
  const [page, setPage] = useState(0)
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [done, setDone] = useState(false)
  const [editing, setEditing] = useState<LineNote>()
  const [moving, setMoving] = useState<LineNote>()
  const editingNotes = useRef<LineNote[]>(empty)
  const generation = useRef(0)
  const list = useRef<HTMLDivElement>(null)
  const trigger = useRef<number>()
  const restore = useRef(false)
  const editor = useRef<HTMLTextAreaElement>(null)
  const file = snapshot?.files.find(f => f.path === path) ?? snapshot?.files[0]
  const lines = useMemo(() => file && !file.binary ? patchLines(file.patch) : [], [file])
  const canEdit = !readOnly && !!scope && !loading && !busy
  const canAnchor = canEdit && !!snapshot?.revision && !snapshot.truncated && file && !file.truncated && !file.binary
  const fresh = useMemo(() => notes.map(note => !!snapshot && matchesReview(note.anchor, snapshot)), [notes, snapshot])
  const offset = page * pageSize

  const refresh = useCallback(async () => {
    const index = ++generation.current
    setLoading(true)
    setError('')
    try {
      const snap = await api.reviewSnapshot(sid)
      if (index !== generation.current || snap.session_id !== sid) return
      setSnapshot(snap)
      setPage(0)
      return snap
    } catch {
      if (index === generation.current) {
        setSnapshot(undefined)
        setError(t('review.unavailable'))
      }
    } finally {
      if (index === generation.current) setLoading(false)
    }
  }, [sid, t])

  useEffect(() => {
    void refresh()
    const focus = () => { void refresh() }
    window.addEventListener('focus', focus)
    return () => { generation.current++; window.removeEventListener('focus', focus) }
  }, [refresh, running])

  useEffect(() => {
    if (done && notes.length) {
      setDone(false)
      void refresh()
    }
  }, [done, notes.length, refresh])

  useEffect(() => { if (editing) editor.current?.focus() }, [editing?.id])

  useEffect(() => {
    if (restore.current && !editing && !busy && !loading) {
      restore.current = false
      list.current?.querySelector<HTMLButtonElement>(`button[data-line="${trigger.current}"]`)?.focus()
    }
  }, [busy, loading, editing])

  async function choose(at: number) {
    if (!canAnchor || !snapshot || !file) return
    if (!moving) editingNotes.current = notes
    trigger.current = at
    const version = generation.current
    setBusy(true)
    setDone(false)
    setError('')
    try {
      const anchor = await makeAnchor(snapshot, file.path, lines, at)
      if (version !== generation.current) return
      const id = moving?.id ?? Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-')
      setEditing({ id, anchor, comment: moving?.comment ?? '', original: moving?.original ?? moving?.anchor })
      setMoving(undefined)
    } catch {
      setError(t('review.unavailable'))
    } finally {
      setBusy(false)
    }
  }

  function cancelEdit() {
    setEditing(undefined)
    setMoving(undefined)
    restore.current = true
  }

  async function change(next: LineNote[], draft = false) {
    if (!canEdit) return
    setBusy(true)
    setDone(false)
    setError('')
    try {
      if (draft || editing) {
        const latest = await refresh()
        if (!latest) return
        const verify = draft ? notes : editing ? [editing] : []
        if (!verify.every(n => matchesReview(n.anchor, latest))) {
          setError(t('review.changed'))
          return
        }
      }
      const message = draft ? reviewMessage(t('review.intro'), notes) : undefined
      if (!await outbox.review(scope, sid, editing ? editingNotes.current : notes, next, message)) {
        setError(t('review.conflict'))
        return
      }
      cancelEdit()
      setDone(draft)
    } finally {
      setBusy(false)
    }
  }

  function save() {
    if (!editing?.comment.trim() || !snapshot || !matchesReview(editing.anchor, snapshot)) return
    const saved = { ...editing, comment: editing.comment.trim() }
    const base = editingNotes.current
    void change(base.some(n => n.id === saved.id) ? base.map(n => n.id === saved.id ? saved : n) : [...base, saved])
  }

  return <div className="flex h-full min-w-0 flex-col bg-[var(--color-background)] text-xs text-[var(--color-foreground)]">
    <header className="flex items-center gap-1 border-b border-[var(--color-border)] px-1 py-1.5">
      <button type="button" className={control} onClick={back} aria-label={t('diff.changes')}><ChevronLeftIcon className="h-4 w-4" /></button>
      <strong className="min-w-0 flex-1">{t('review.title')}</strong>
      <code title={snapshot?.revision} className={muted}>{snapshot?.revision.slice(0, 8)}</code>
      <button type="button" className={control} disabled={busy || loading} aria-label={t('diff.refresh')} onClick={() => void refresh()}><ArrowPathIcon className="h-4 w-4" /></button>
    </header>
    {error && <p role="alert" className="px-3 pt-2 text-[var(--color-error-fg)]">{error}</p>}
    {done && queue?.items.some(item => item.review && item.state === 'draft') && <p role="status" className="px-3 pt-2 text-[var(--color-success-fg)]">{t('review.saved')}</p>}
    <div aria-busy={loading} className="min-h-0 flex-1 overflow-y-auto [overflow-wrap:anywhere]">
      {snapshot && !loading && <Checks snap={snapshot} />}
      {!!notes.length && <section className="space-y-2 border-b border-[var(--color-border)] p-3">
        {notes.map((note, i) => <div key={note.id} className="space-y-1 rounded-[var(--radius-md)] bg-[var(--color-muted)] p-2">
          <div className="flex items-start gap-1">
            <code className="min-w-0 flex-1">{i + 1}. {location(note.anchor)}</code>
            {!readOnly && <>
              <button type="button" className={control} disabled={!canEdit || !!editing || !!moving} aria-label={t('review.relocate') + ' ' + (i + 1)}
                onClick={() => { editingNotes.current = notes; setMoving(note); setDone(false) }}><PencilIcon className="h-3.5 w-3.5" /></button>
              <button type="button" className={control} disabled={!canEdit || !!editing || !!moving} aria-label={t('review.remove') + ' ' + (i + 1)}
                onClick={() => void change(notes.filter(n => n.id !== note.id))}><XMarkIcon className="h-3.5 w-3.5" /></button>
            </>}
          </div>
          <p className="whitespace-pre-wrap">{note.comment}</p>
          <pre className="overflow-x-auto py-0.5">{note.anchor.text}</pre>
          {!loading && !fresh[i] && <p className="font-medium text-[var(--color-error-fg)]">{t('review.changed')}</p>}
          <details>
            <summary className={muted + ' cursor-pointer'}>{t('review.original')} · {(note.original ?? note.anchor).revision.slice(0, 8)}</summary>
            <code>{location(note.original ?? note.anchor)}</code>
            <pre className="overflow-x-auto py-1">{(note.original ?? note.anchor).context}</pre>
          </details>
        </div>)}
      </section>}
      {loading && <p role="status" className="p-3">{t('common.loading')}</p>}
      {snapshot && <>
        <div className="sticky top-0 space-y-2 bg-[var(--color-background)] p-3">
          <p className={muted}>{snapshot.branch} · {snapshot.base_sha.slice(0, 8)} → {snapshot.head.slice(0, 8)}</p>
          {!snapshot.revision && <p>{t('worktree.incomplete')}</p>}
          {!file ? <p>{t('diff.noChanges')}</p> : <>
            <select aria-label={t('rightPanel.files')} className={field} value={file.path} onChange={e => { setPath(e.target.value); setPage(0) }}>
              {snapshot.files.map(f => <option key={f.path} value={f.path}>{f.path} · +{f.additions} −{f.deletions}</option>)}
            </select>
            <p className={muted}>{file.binary ? t('worktree.binary') : !canAnchor ? t('review.readOnly') : t('review.hint')}</p>
          </>}
        </div>
        {lines.length > pageSize && <div className="flex items-center justify-center gap-2">
          <button className={control} aria-label={t('review.previous')} disabled={!page} onClick={() => setPage(page - 1)}><ChevronLeftIcon className="h-4 w-4" /></button>
          <span>{page + 1} / {Math.ceil(lines.length / pageSize)}</span>
          <button className={control} aria-label={t('review.next')} disabled={offset + pageSize >= lines.length} onClick={() => setPage(page + 1)}><ChevronRightIcon className="h-4 w-4" /></button>
        </div>}
        <div ref={list} className="overflow-x-auto pb-4 font-mono text-[11px]">
          {lines.slice(offset, offset + pageSize).map((row, i) => {
            const style = row.old && !row.next ? 'bg-[var(--color-error-bg)] text-[var(--color-error-fg)]'
              : row.next && !row.old ? 'bg-[var(--color-success-bg)] text-[var(--color-success-fg)]' : muted
            const key = offset + i
            const info = <><span className="select-none tabular-nums">{row.old || ''}</span><span className="select-none tabular-nums">{row.next || ''}</span><span className="select-text whitespace-pre pr-3 text-left">{row.text}</span></>
            const cls = style + ' grid w-max min-w-full grid-cols-[4ch_4ch_1fr] gap-1.5 px-2 py-1 text-right'
            if (!canAnchor || !(row.old || row.next) || row.text.length > 4096 || editing || (notes.length >= 20 && !moving)) return <div key={key} className={cls}>{info}</div>
            return <button key={key} type="button" data-line={key} className={cls + ' hover:underline focus-visible:outline-2 focus-visible:outline-inset focus-visible:outline-[var(--color-primary)]'}
              aria-label={t('review.line') + ' ' + (row.next ? '+' + row.next : '−' + row.old) + ' ' + row.text.slice(1, 120)}
              onClick={e => { if (e.detail === 0 || !window.getSelection()?.toString()) void choose(key) }}>{info}</button>
          })}
        </div>
      </>}
    </div>
    {!readOnly && <footer className="max-h-[45%] space-y-2 overflow-y-auto border-t border-[var(--color-border)] p-3">
      {editing ? <>
        <code className="block truncate">{location(editing.anchor)} · {editing.anchor.text}</code>
        <textarea ref={editor} className={field} rows={3} maxLength={2000} aria-label={t('review.comment')} placeholder={t('review.comment')}
          value={editing.comment} onChange={e => setEditing({ ...editing, comment: e.target.value })}
          onKeyDown={e => { if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') { e.preventDefault(); save() } }} />
        <div className="flex flex-wrap justify-end gap-2">
          <button className={control} onClick={cancelEdit}>{t('common.cancel')}</button>
          <button className={primary} disabled={!canEdit || !editing.comment.trim() || !snapshot || !matchesReview(editing.anchor, snapshot)} onClick={save}>{t('review.add')}</button>
        </div>
      </> : moving ? <div className="flex items-center gap-1">
        <p className="flex-1">{t('review.choose')}</p><button className={control} onClick={cancelEdit}>{t('common.cancel')}</button>
      </div> : notes.length ? <button className={primary + ' w-full'} disabled={!canEdit || !fresh.every(Boolean)} onClick={() => void change([], true)}>
        {t('review.draft')} · {notes.length}
      </button> : <span className={muted}>{t('review.local')}</span>}
    </footer>}
  </div>
}
