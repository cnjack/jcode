import { useState, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'
import { ClipboardDocumentIcon, PaperClipIcon, PencilIcon, XMarkIcon } from '@heroicons/react/24/outline'
import { editable, outbox } from '../app/outbox'
import type { ConversationQueue, Outgoing } from '../lib/outboxStore'

const action = 'shrink-0 rounded-[var(--radius-md)] px-1 py-1 hover:bg-[var(--color-secondary)] hover:text-[var(--color-foreground)]'
const link = action + ' font-medium text-[var(--color-primary)]'

function Item({ item, sid, steer, paused }: { item: Outgoing; sid: string; steer: boolean; paused: boolean }) {
  const { t } = useTranslation()
  const [edit, setEdit] = useState(false)
  const [text, setText] = useState(item.text)
  const [files, setFiles] = useState(item.files)
  const [citation, setCitation] = useState(item.citation)
  const [copied, setCopied] = useState(false)
  const canEdit = editable(item.state)
  const failed = ['failed', 'missingFile', 'unavailable', 'sourceUnavailable', 'reviewChanged'].includes(item.state)
  const count = (item.files?.length ?? 0) + (item.images?.length ?? 0) + Number(!!item.citation)
  const label = item.fallback && item.state === 'waiting' ? 'fallback' : item.state

  async function copy() {
    try {
      await navigator.clipboard.writeText(item.text)
      setCopied(true)
      setTimeout(() => setCopied(false), 1600)
    } catch {
      setEdit(true)
    }
  }

  return (
    <div className="min-w-0 py-1">
      <div className="flex items-center gap-1">
        <span className="min-w-0 flex-1 truncate text-[var(--color-foreground)]" title={item.text}>
          {item.text || item.files?.[0]?.name}
        </span>
        {count > 0 && <span className="flex items-center gap-0.5"><PaperClipIcon className="h-3.5 w-3.5" />{count}</span>}
        {item.text && <button type="button" className={action} title={t('chat.delivery.copy')} aria-label={t('chat.delivery.copy')} onClick={() => void copy()}>
          {copied ? t('chat.delivery.copied') : <ClipboardDocumentIcon className="h-3.5 w-3.5" />}
        </button>}
        {canEdit && !item.review && !edit && (
          <button type="button" className={action} aria-label={t('common.edit')} title={t('common.edit')} onClick={() => setEdit(true)}>
            <PencilIcon className="h-3.5 w-3.5" />
          </button>
        )}
        {canEdit && <button type="button" className={action} aria-label={t('chat.removeQueued')} title={t('chat.removeQueued')}
          onClick={() => void outbox.change(sid, item.id, 'remove')}><XMarkIcon className="h-3.5 w-3.5" /></button>}
      </div>
      <div className="flex flex-wrap items-center gap-x-2">
        <span role="status" className={failed ? 'text-[var(--color-destructive)]' : ''}>
          {item.state === 'reviewChanged' ? t('review.changed') : item.state === 'sourceUnavailable' ? t('historySource.stale') : t('chat.delivery.' + (paused && !failed && item.state !== 'draft' && canEdit ? 'paused' : label))}
        </span>
        {steer && !item.review && !item.fallback && !edit && !count && !item.text.startsWith('/') && ['queued', 'waiting'].includes(item.state) &&
          <button className={link} type="button" onClick={() => outbox.wake(sid, item.id)}>{t('chat.delivery.steer')}</button>}
        {canEdit && !edit && item.state !== 'reviewChanged' && item.state !== 'draft' &&
          <button className={action} type="button" onClick={() => void outbox.change(sid, item.id, 'draft')}>{t('chat.delivery.saveDraft')}</button>}
        {item.review && canEdit && !edit && <button className={action} type="button"
          onClick={() => void outbox.reopenReview(outbox.getSnapshot().scope, sid, item.id)}>{t('review.reopen')}</button>}
        {(failed || item.state === 'draft') && item.state !== 'reviewChanged' && !edit &&
          <button className={link} type="button" onClick={() => void outbox.change(sid, item.id, 'retry')}>
            {t(item.state === 'draft' ? 'chat.send' : 'common.retry')}
          </button>}
        {item.state === 'unknown' && <button type="button" className={link} onClick={() => outbox.wake(sid)}>{t('common.retry')}</button>}
      </div>
      {item.review && <details className="mt-1">
        <summary className="cursor-pointer">{t('review.title')} · {item.review.length}</summary>
        <pre className="max-h-44 overflow-y-auto whitespace-pre-wrap py-1 [overflow-wrap:anywhere]">{item.text}</pre>
      </details>}
      {edit && (
        <div className="mt-1 flex flex-col gap-1">
          <textarea className="w-full rounded-[var(--radius-md)] bg-[var(--color-surface)] p-2 text-[var(--color-foreground)]"
            aria-label={t('common.edit')} rows={3} readOnly={!canEdit} value={text} onChange={e => setText(e.target.value)} />
          {citation && <button type="button" className={link} disabled={!canEdit} onClick={() => setCitation(undefined)}>{t('historySource.remove')}</button>}
          {files?.map((file, i) => <span key={i} className="truncate" title={file.path || file.name}>{file.name}</span>)}
          {canEdit && !!item.files?.length && <label>
            {t('chat.delivery.replace')}
            <input type="file" multiple className="block max-w-full" onChange={e => {
              if (e.target.files?.length) setFiles(Array.from(e.target.files, file => ({ name: file.name, file })))
            }} />
          </label>}
          <div className="flex items-center gap-2">
            {canEdit && <button type="button" className={link} disabled={!text.trim() && !files?.length && !item.images?.length}
              onClick={() => void outbox.change(sid, item.id, 'draft', { text: text.trim(), files, images: item.images, citation })}>
              {t('chat.delivery.saveDraft')}
            </button>}
            <button type="button" className={action} onClick={() => { setText(item.text); setFiles(item.files); setCitation(item.citation); setEdit(false) }}>{t('common.cancel')}</button>
          </div>
        </div>
      )}
    </div>
  )
}

function Queue({ queue, running }: { queue: ConversationQueue; running: boolean }) {
  const { t } = useTranslation()
  const { sessionId, items, paused } = queue
  const head = items.find(m => m.state !== 'draft')
  return (
    <div className="mb-1.5 rounded-[var(--radius-lg)] border border-[var(--color-border)] bg-[var(--color-muted)] px-2">
      {head && <button type="button" className={link} onClick={() => void outbox.pause(sessionId, !paused)}>
        {t(paused ? 'chat.delivery.resume' : 'chat.delivery.pause')}
      </button>}
      {items.map(m => <Item key={m.id} item={m} sid={sessionId} paused={paused} steer={running && m === head && !paused} />)}
    </div>
  )
}

export function DeliveryQueue({ sid, running }: { sid: string; running: boolean }) {
  const { t } = useTranslation()
  const { queues, notices } = useSyncExternalStore(outbox.subscribe, outbox.getSnapshot)
  const current = queues.get(sid)
  const other = Array.from(queues.values()).filter(q => q.sessionId !== sid &&
    q.items.some(m => ['failed', 'unavailable', 'missingFile', 'sourceUnavailable', 'reviewChanged', 'draft', 'unknown'].includes(m.state)))
  const notice = notices.get(sid)
  if (!current?.items.length && !notice && !other.length) return null
  return (
    <div className="max-h-[30vh] overflow-y-auto px-1 pb-1 text-xs text-[var(--color-muted-foreground)]">
      {notice && <div role="status" className="py-1">{t(notice === 'changed' ? 'historySource.changed' : 'chat.delivery.' + notice)}</div>}
      {!!current?.items.length && <Queue queue={current} running={running} />}
      {other.length > 0 && <details>
        <summary className="cursor-pointer">{t('chat.delivery.other')} ({other.length})</summary>
        {other.map(q => <div key={q.sessionId}><span>{q.sessionId.slice(0, 8)}</span><Queue queue={q} running={false} /></div>)}
      </details>}
    </div>
  )
}
