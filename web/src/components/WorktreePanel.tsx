import { useCallback, useEffect, useRef, useState } from 'react'
import { ArrowPathIcon, CheckIcon, FolderPlusIcon, XMarkIcon } from '@heroicons/react/24/outline'
import { useTranslation } from 'react-i18next'
import { api } from '../lib/api'
import type { ChangeSet, Worktree, WorktreePreview } from '../lib/worktree'
import { outbox } from '../app/outbox'
import { openWorktree, store } from '../app/store'
import { useAppSelector } from '../app/hooks'

const muted = 'text-[var(--color-muted-foreground)]'
const button = 'inline-flex items-center justify-center gap-1.5 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-background)] px-2.5 py-1.5 text-xs font-medium hover:bg-[var(--color-muted)] disabled:opacity-45'
const primary = 'inline-flex items-center justify-center gap-1.5 rounded-[var(--radius-md)] bg-[var(--color-primary)] px-3 py-1.5 text-xs font-medium text-[var(--color-primary-foreground)] disabled:opacity-45'
const input = 'min-w-0 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-background)] px-2.5 py-1.5 text-sm'

function recentText() {
  const turns: string[] = []
  for (const item of store.getState().chat.timeline) {
    if (item.kind !== 'message' || !['user', 'assistant'].includes(item.data.role)) continue
    turns.push(item.data.role + '\n' + item.data.content)
  }
  return turns.slice(-6).join('\n\n').slice(-6000)
}

function Evidence({ revision, saved, label }: { revision: string; saved?: string; label: string }) {
  const { t } = useTranslation()
  if (!saved) return null
  return <span className={saved === revision ? 'text-[var(--color-success-fg)]' : muted}>
    {label} · {saved === revision ? t('worktree.current') : t('worktree.stale')}
  </span>
}

export function WorktreePanel({ session, close }: { session: string; close: () => void }) {
  const { t } = useTranslation()
  const dialog = useRef<HTMLDialogElement>(null)
  const [preview, setPreview] = useState<WorktreePreview>()
  const [branch, setBranch] = useState('')
  const [carry, setCarry] = useState(false)
  const [handoff, setHandoff] = useState(recentText)
  const [selected, setSelected] = useState('')
  const [changes, setChanges] = useState<ChangeSet>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const running = useAppSelector(s => s.chat.isRunning)
  const path = useAppSelector(s => s.session.projectPath)
  const active = preview?.trees.find(row => row.id === selected)
  const own = preview?.trees.find(row => row.path === path)
  const seq = useRef(0)

  const load = useCallback(async (id: string) => {
    const generation = ++seq.current
    const snapshot = await api.worktrees(session)
    if (seq.current !== generation) return
    setPreview(snapshot)
    const row = snapshot.trees.find(r => r.id === id && !r.archived && !r.issue)
    setSelected(row?.id || '')
    setChanges(undefined)
    if (row) {
      const change = await api.worktreeChanges(session, row.id)
      if (seq.current === generation) setChanges(change)
    }
  }, [session])

  useEffect(() => {
    const el = dialog.current
    el?.showModal?.()
    let disposed = false
    void load('').catch(e => { if (!disposed) setError(e.message) })
    return () => { disposed = true; seq.current++; el?.close?.() }
  }, [load])

  async function act(fn: () => Promise<void>) {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await fn()
    } catch (e) {
      setError(e instanceof Error ? e.message : t('worktree.unavailable'))
      await load(selected).catch(() => setChanges(undefined))
    } finally {
      setBusy(false)
    }
  }

  async function open(projectPath: string, draft = '') {
    const scope = outbox.getSnapshot().scope
    if (draft && !scope) throw new Error(t('worktree.unavailable'))
    const next = await store.dispatch(openWorktree({ expectedSessionId: session, projectPath })).unwrap()
    if (!next) throw new Error(t('worktree.unavailable'))
    if (draft && outbox.getSnapshot().scope === scope) {
      await outbox.enqueue(next, { text: draft }, true)
    }
    close()
  }

  async function create() {
    if (!preview || running) return
    const current = seq.current
    const created = await api.worktreeAction(session, { action: 'create', branch: branch.trim(), base: preview.plan.base })
    if (seq.current !== current) return
    setBranch('')
    await open(created.path, carry ? handoff.trim() : '')
  }

  async function move(row: Worktree) {
    await api.worktreeAction(session, { action: row.archived ? 'restore' : 'recycle', id: row.id, owner: row.owner })
    await load('')
  }

  async function record(action: 'check' | 'review') {
    if (!changes?.revision) return
    await api.worktreeAction(session, { action, id: selected, revision: changes.revision })
    await load(selected)
  }

  const dismiss = () => { seq.current++; close() }
  const p = preview?.plan
  return (
    <dialog ref={dialog} aria-label={t('worktree.title')} onCancel={dismiss}
      className="m-auto w-[min(95vw,44rem)] max-w-none rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface)] p-0 text-[var(--color-foreground)] shadow-[var(--shadow-lg)] backdrop:bg-[color-mix(in_srgb,var(--color-background)_60%,transparent)]">
      <div className="flex max-h-[87dvh] flex-col">
        <header className="flex items-center gap-3 border-b border-[var(--color-border)] px-4 py-3">
          <FolderPlusIcon className="h-4 w-4" />
          <h2 className="flex-1 text-sm font-semibold">{t('worktree.title')}</h2>
          <button type="button" className={button} disabled={busy} aria-label={t('worktree.refresh')} onClick={() => void act(() => load(selected))}><ArrowPathIcon className="h-4 w-4" /></button>
          <button type="button" aria-label={t('common.close')} onClick={dismiss}><XMarkIcon className="h-4 w-4" /></button>
        </header>
        {error && <p role="alert" className="px-4 pt-3 text-xs text-[var(--color-error-fg)] [overflow-wrap:anywhere]">{error}</p>}
        <div className="min-w-0 space-y-4 overflow-y-auto p-4 text-xs">
          {p && !own && (
            <section className="space-y-2.5">
              <h3 className="font-medium">{t('worktree.base')} · <code>{p.branch} @ {p.base.slice(0,10)}</code></h3>
              <p className={muted}>{t('worktree.excluded', { staged: p.staged, unstaged: p.unstaged, untracked: p.untracked })}</p>
              <div className="flex flex-wrap gap-2">
                <input className={input + ' flex-1'} aria-label={t('worktree.branch')} placeholder={t('worktree.branch')} value={branch} onChange={e => setBranch(e.target.value)} />
                <button className={primary} disabled={busy || running} onClick={() => void act(create)}>{t('worktree.create')}</button>
              </div>
              {running && <p className={muted}>{t('worktree.busy')}</p>}
              {(handoff || carry) && <label className="flex items-center gap-2"><input type="checkbox" checked={carry} onChange={e => setCarry(e.target.checked)} />{t('worktree.handoff')}</label>}
              {carry && <textarea aria-label={t('worktree.handoff')} className={input + ' w-full'} rows={5} value={handoff} onChange={e => setHandoff(e.target.value)} />}
            </section>
          )}
          {own && <button className={button} disabled={busy || running} onClick={() => void act(() => open(own.source))}>{t('worktree.back')}</button>}
          {preview?.trees.slice().sort((a,b) => b.created.localeCompare(a.created)).map(row => (
            <section key={row.id} className="space-y-2 rounded-[var(--radius-lg)] border border-[var(--color-border)] p-3 [overflow-wrap:anywhere]">
              <h3 className="flex flex-wrap items-center gap-2 font-semibold">
                <code>{row.branch}</code>
                <span className={muted}>{row.base.slice(0, 10)} · {row.archived ? t('worktree.recycled') : t('worktree.kept')}</span>
              </h3>
              <details className={muted}>
                <summary className="cursor-pointer">{t('worktree.path')}</summary>
                <code className="select-text [overflow-wrap:anywhere]">{row.path}</code>
              </details>
              {row.issue ? <p role="alert" className="text-[var(--color-error-fg)]">{row.issue}</p> : (
                <div className="flex flex-wrap gap-1.5">
                  {!row.archived && <>
                    <button className={button} disabled={busy} onClick={() => void act(() => load(row.id))}>{t('worktree.inspect')}</button>
                    {row !== own && <button className={button} disabled={running || busy} onClick={() => void act(() => open(row.path))}>{t('worktree.open')}</button>}
                  </>}
                  {row !== own && <button className={button} disabled={busy} onClick={() => void act(() => move(row))}>{t(row.archived ? 'worktree.restore' : 'worktree.recycle')}</button>}
                </div>
              )}
              {active === row && changes && (
                <div className="space-y-2 border-t border-[var(--color-border)] pt-2">
                  <p className={muted}>{changes.head.slice(0,10)} · {t('worktree.files', { n: changes.files.length, count: changes.files.length })}</p>
                  {!changes.revision && <p role="alert">{t('worktree.incomplete')}</p>}
                  {changes.files.map(file => (
                    <details key={file.path}>
                      <summary className="cursor-pointer font-mono">{file.status} · {file.path} · +{file.additions} −{file.deletions}</summary>
                      <pre className="mt-1 max-h-64 overflow-auto bg-[var(--color-muted)] p-2 text-[11px] leading-relaxed">{file.binary ? t('worktree.binary') : file.patch}</pre>
                    </details>
                  ))}
                  <div className="flex flex-wrap gap-2">
                    <button className={button} disabled={busy || !changes.revision} onClick={() => void act(() => record('check'))}>{t('worktree.check')}</button>
                    <button className={button} disabled={busy || !changes.revision || changes.files.some(f => f.binary)} onClick={() => void act(() => record('review'))}><CheckIcon className="h-3.5 w-3.5" />{t('worktree.review')}</button>
                  </div>
                  <div aria-live="polite" className="flex flex-wrap gap-3">
                    <Evidence label={t('worktree.checked')} saved={row.check} revision={changes.revision} />
                    <Evidence label={t('worktree.reviewed')} saved={row.review} revision={changes.revision} />
                  </div>
                </div>
              )}
            </section>
          ))}
          <p className={muted}>{t('worktree.policy')}</p>
        </div>
      </div>
    </dialog>
  )
}
