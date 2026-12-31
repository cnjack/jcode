import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ConversationQueue, OutboxStore } from '../lib/outboxStore'
import { sessionControls } from '../lib/sessionControl'
import { Outbox } from './outbox'

function memory(): OutboxStore {
  const rows = new Map<string, ConversationQueue>()
  return {
    async list(scope) {
      return Array.from(rows).filter(([key]) => key.startsWith(scope + '/')).map(([, q]) => structuredClone(q))
    },
    async update(scope, sessionId, edit) {
      const key = scope + '/' + sessionId
      const q = structuredClone(rows.get(key) ?? { sessionId, paused: false, items: [] })
      edit(q)
      if (q.items.length || q.staged || q.notes?.length) rows.set(key, q)
      else rows.delete(key)
      return structuredClone(q)
    },
  }
}

const sid = 'task-a'
const scope = 'install-1'
const missing = { scope, status: 'missing' as 'missing' | 'received', ready: true, steered: false }
const accepted = { session_id: sid, status: 'processing' }
const failure = (status: number, code: string) => Object.assign(new Error(code), { status, code })
const boxes: Outbox[] = []
const wait = (check: () => void) => vi.waitFor(check, { timeout: 1200, interval: 5 })
function fixture(db = memory(), principal = scope) {
  const transport = {
    deliveryScope: vi.fn(async () => ({ scope: principal })),
    receipt: vi.fn(async () => ({ ...missing, scope: principal })),
    chat: vi.fn(async () => accepted),
    uploadTaskFile: vi.fn(async () => ({ path: '/files/test', name: 'test', size: 10 })),
  }
  const box = new Outbox(db, transport)
  boxes.push(box)
  const head = () => box.getSnapshot().queues.get(sid)?.items[0]
  return { box, head, db, ...transport }
}
beforeEach(() => { vi.stubGlobal('BroadcastChannel', undefined) })
afterEach(() => {
  boxes.splice(0).forEach(b => b.stop())
  sessionControls.configure(false)
  vi.unstubAllGlobals()
})

describe('durable task outbox', () => {
  it('takes the epoch before the async save and drains all stale entries as an observer', async () => {
    const { box, chat, deliveryScope, db } = fixture()
    let complete!: () => void
    deliveryScope.mockImplementationOnce(() => new Promise(resolve => {
      complete = () => resolve({ scope })
    }))
    let observer = false
    sessionControls.configure(true, async id => ({
      session_id: id, state: observer ? 'observer' : 'controller', owner: 'Desktop',
      epoch: observer ? 'next' : 'old', expires_at: Date.now() + 60000,
    }))
    await sessionControls.refresh(sid)
    const a = box.enqueue(sid, { text: 'old-a' })
    const b = box.enqueue(sid, { text: 'old-b' })
    observer = true
    await sessionControls.refresh(sid)
    complete()
    await Promise.all([a,b])
    await vi.waitFor(async () => {
      const [row] = await db.list(scope)
      expect(row.items.map(i => [i.state, i.controlEpoch])).toEqual([['draft','old'],['draft','old']])
    })
    expect(chat).not.toHaveBeenCalled()
  })

  it('continues with the next eligible message after returning old heads to drafts', async () => {
    const { box, db, chat } = fixture()
    sessionControls.configure(true, async id => ({
      session_id: id, state: 'controller', epoch: 'new', expires_at: Date.now() + 60000, owner: 'Desktop',
    }))
    await sessionControls.refresh(sid)
    await db.update(scope, sid, row => {
      for (const id of ['old-1','old-2','new']) row.items.push({
        id, state: 'queued', text: id, controlEpoch: id.slice(0, 3),
      })
    })
    await box.start()
    box.wake(sid)
    await wait(() => expect(chat).toHaveBeenCalledTimes(1))
    expect(chat.mock.calls[0]).toContain('new')
  })

  it('checks the old receipt and restores an unsent message to drafts after handoff', async () => {
    const { box, chat, head, receipt } = fixture()
    let epoch = 'initial'
    sessionControls.configure(true, async id => ({
      session_id: id, state: 'controller', epoch, expires_at: Date.now() + 60000, owner: 'desktop',
    }))
    await sessionControls.refresh(sid)
    receipt.mockResolvedValueOnce({ ...missing, ready: false })
    await box.enqueue(sid, { text: 'wait for this' })
    await wait(() => expect(head()?.state).toBe('waiting'))
    epoch = 'after-handoff'
    await sessionControls.refresh(sid)
    box.wake(sid)
    await wait(() => expect(head()?.state).toBe('draft'))
    expect(head()?.text).toBe('wait for this')
    expect(receipt).toHaveBeenCalledTimes(2)
    expect(chat).not.toHaveBeenCalled()
  })

  it('retains the same head on a 409 and retries only on confirmed readiness', async () => {
    const { box, chat, head, receipt } = fixture()
    chat.mockRejectedValueOnce(failure(409, 'busy'))
    await box.enqueue(sid, { text: 'test' })
    await wait(() => expect(head()?.state).toBe('waiting'))
    const id = head()!.id
    receipt.mockResolvedValue({ ...missing, ready: false })
    box.wake(sid)
    box.wake(sid)
    await wait(() => expect(receipt.mock.calls.length).toBeGreaterThan(1))
    expect(chat).toHaveBeenCalledTimes(1)
    receipt.mockResolvedValue(missing)
    box.wake(sid)
    await wait(() => expect(head()).toBeUndefined())
    expect(chat).toHaveBeenCalledTimes(2)
    expect(chat).toHaveBeenLastCalledWith('test', undefined, sid, undefined, expect.objectContaining({ message_id: id }))
  })

  it('retains failures across a restart, with no replay after a change of identity', async () => {
    const a = fixture()
    a.chat.mockRejectedValueOnce(failure(503, 'unavailable_model'))
    await a.box.enqueue(sid, { text: 'private', images: [{ data: 'AAAA', media_type: 'image/png' }] })
    await wait(() => expect(a.head()?.state).toBe('failed'))
    const id = a.head()!.id
    a.box.stop()
    const other = fixture(a.db, 'unrelated')
    await other.box.start()
    expect(other.head()).toBeUndefined()
    const b = fixture(a.db)
    await b.box.start()
    expect(b.head()?.images?.[0].data).toBe('AAAA')
    expect(b.chat).not.toHaveBeenCalled()
    await b.box.change(sid, id, 'retry')
    await wait(() => expect(b.chat).toHaveBeenCalledTimes(1))
    expect(b.chat).toHaveBeenCalledWith('private', undefined, sid, expect.any(Array), expect.objectContaining({ message_id: id }))
  })

  it('queries an uncertain receipt before any retry, even after a browser restart', async () => {
    const a = fixture()
    a.chat.mockRejectedValueOnce(new TypeError('lost acknowledgement'))
    await a.box.enqueue(sid, { text: 'received once' })
    await wait(() => expect(a.head()?.state).toBe('unknown'))
    a.box.stop()
    const b = fixture(a.db)
    b.receipt.mockResolvedValue({ ...missing, status: 'received' })
    await b.box.start()
    await wait(() => expect(b.head()).toBeUndefined())
    expect(b.receipt).toHaveBeenCalledTimes(1)
    expect(b.chat).not.toHaveBeenCalled()
  })

  it('does not lose an offline input or accidentally submit a draft', async () => {
    const { box, head, chat, receipt } = fixture()
    receipt.mockRejectedValue(new TypeError('offline'))
    await box.enqueue(sid, { text: 'local' })
    await wait(() => expect(receipt).toHaveBeenCalled())
    expect(head()?.text).toBe('local')
    expect(chat).not.toHaveBeenCalled()
    await box.change(sid, head()!.id, 'draft', { text: 'changed' })
    receipt.mockResolvedValue(missing)
    await box.enqueue(sid, { text: 'next' })
    box.reconnect()
    await wait(() => expect(chat).toHaveBeenCalledTimes(1))
    expect(chat).toHaveBeenCalledWith('next', undefined, sid, undefined, expect.anything())
    expect(head()).toMatchObject({ text: 'changed', state: 'draft' })
  })

  it('preserves a paused file until resume and refuses to send a missing attachment', async () => {
    const a = fixture()
    a.receipt.mockResolvedValue({ ...missing, ready: false })
    await a.box.enqueue(sid, { text: 'context', files: [{ name: 'test', file: new File(['text'], 'test') }] })
    await wait(() => expect(a.head()?.state).toBe('waiting'))
    await a.box.pause(sid, true)
    a.box.stop()
    const b = fixture(a.db)
    await b.box.start()
    expect(b.head()?.files?.length).toBe(1)
    expect(b.chat).not.toHaveBeenCalled()
    await b.box.pause(sid, false)
    await wait(() => expect(b.head()).toBeUndefined())
    expect(b.uploadTaskFile).toHaveBeenCalledTimes(1)
    expect(b.chat).toHaveBeenCalledWith(expect.stringContaining('/files/test'), undefined, sid, undefined,
      expect.objectContaining({ files: ['/files/test'] }))
    await b.box.enqueue(sid, { text: 'context', files: [{ name: 'missing' }] })
    await wait(() => expect(b.head()?.state).toBe('missingFile'))
    expect(b.chat).toHaveBeenCalledTimes(1)
  })

  it('makes one explicit offer, then falls back to an ordinary turn using the same id', async () => {
    const { box, head, chat, receipt } = fixture()
    receipt.mockResolvedValue({ ...missing, ready: false })
    await box.enqueue(sid, { text: 'add now' })
    await wait(() => expect(head()?.state).toBe('waiting'))
    const id = head()!.id
    chat.mockRejectedValueOnce(failure(409, 'next_turn'))
    box.wake(sid, id)
    await wait(() => expect(head()?.fallback).toBe(true))
    expect(chat).toHaveBeenCalledWith('add now', undefined, sid, undefined, expect.objectContaining({ steer: true, message_id: id }))
    receipt.mockResolvedValue(missing)
    box.wake(sid)
    await wait(() => expect(head()).toBeUndefined())
    expect(chat).toHaveBeenLastCalledWith('add now', undefined, sid, undefined, expect.objectContaining({ steer: false, message_id: id }))
  })

  it('serializes two windows and duplicate idle events against the same persisted head', async () => {
    let lock: Promise<void> = Promise.resolve()
    vi.stubGlobal('navigator', { locks: { request: (_name: string, run: () => Promise<void>) => {
      lock = lock.then(run)
      return lock
    } } })
    const a = fixture()
    await a.box.enqueue(sid, { text: 'original task' }, true)
    const id = a.head()!.id
    const b = fixture(a.db)
    await b.box.start()
    await a.box.change(sid, id, 'retry')
    b.box.wake(sid)
    a.box.wake(sid)
    await wait(() => {
      expect(a.head()).toBeUndefined()
      expect(b.head()).toBeUndefined()
    })
    expect(a.chat.mock.calls.length + b.chat.mock.calls.length).toBe(1)
  })

  it('checks a proxy 503 against the receipt before offering to edit', async () => {
    const a = fixture()
    a.receipt.mockResolvedValueOnce(missing).mockResolvedValue({ ...missing, status: 'received' })
    a.chat.mockRejectedValueOnce(failure(503, 'proxy'))
    await a.box.enqueue(sid, { text: 'accepted upstream' })
    await wait(() => expect(a.head()).toBeUndefined())
    expect(a.receipt).toHaveBeenCalledTimes(2)
    expect(a.chat).toHaveBeenCalledTimes(1)
  })

  it('keeps the editor intact on local storage failure', async () => {
    const a = fixture()
    vi.spyOn(a.db, 'update').mockRejectedValue(new Error('quota exceeded'))
    expect(await a.box.enqueue(sid, { text: 'still typing' })).toBe(false)
    expect(a.box.getSnapshot().notices.get(sid)).toBe('storage')
    expect(a.chat).not.toHaveBeenCalled()
  })
})

describe('delivery acknowledgement and removal races', () => {
  it('keeps a lost POST protected when the next receipt query itself fails', async () => {
    const a = fixture()
    a.chat.mockRejectedValueOnce(new TypeError('lost'))
    await a.box.enqueue(sid, { text: 'check first' })
    await wait(() => expect(a.head()?.state).toBe('unknown'))
    const id = a.head()!.id
    a.receipt.mockRejectedValueOnce(failure(503, 'unavailable'))
    a.box.reconnect()
    await wait(() => expect(a.receipt).toHaveBeenCalledTimes(2))
    await a.box.change(sid, id, 'remove')
    expect(a.head()?.id).toBe(id)
    expect(a.chat).toHaveBeenCalledTimes(1)
  })

  it('blocks deletion while a POST owns the head even in another tab', async () => {
    const a = fixture()
    let done!: (result: typeof accepted) => void
    a.chat.mockImplementationOnce(() => new Promise(resolve => { done = resolve }))
    await a.box.enqueue(sid, { text: 'busy' })
    await wait(() => expect(a.chat).toHaveBeenCalledTimes(1))
    expect(await a.box.prepareDelete(sid)).toBe('busy')
    expect(a.head()?.state).toBe('sending')
    done(accepted)
    await wait(() => expect(a.head()).toBeUndefined())
    await a.box.enqueue(sid, { text: 'draft' }, true)
    const b = fixture(a.db)
    await b.box.start()
    expect(await b.box.prepareDelete(sid)).toBe('ready')
    expect(await a.box.prepareDelete(sid)).toBe('paused')
    expect(await b.box.clear(sid)).toBe(true)
    expect(b.head()).toBeUndefined()
  })

  it('does not report successful pause or deletion on a failed local write', async () => {
    const a = fixture()
    await a.box.enqueue(sid, { text: 'draft' }, true)
    vi.spyOn(a.db, 'update').mockRejectedValue(new Error('quota'))
    expect(await a.box.pause(sid, true)).toBe(false)
    expect(await a.box.prepareDelete(sid)).toBe('storage')
    expect(await a.box.clear(sid)).toBe(false)
    expect(a.head()?.text).toBe('draft')
  })

  it('uploads a retained file again after expiry but keeps native references', async () => {
    const a = fixture()
    a.chat.mockRejectedValueOnce(failure(409, 'attachment_missing'))
    await a.box.enqueue(sid, { text: 'files', files: [
      { name: 'browser', file: new File(['text'], 'browser'), path: '/old' },
      { name: 'native', path: '/native' },
    ] })
    await wait(() => expect(a.head()?.state).toBe('missingFile'))
    expect(a.head()?.files?.map(f => f.path)).toEqual([undefined, '/native'])
    await a.box.change(sid, a.head()!.id, 'retry')
    await wait(() => expect(a.head()).toBeUndefined())
    expect(a.uploadTaskFile).toHaveBeenCalledTimes(1)
    expect(a.chat).toHaveBeenLastCalledWith(expect.stringContaining('/files/test'), undefined, sid, undefined,
      expect.objectContaining({ files: ['/files/test', '/native'] }))
  })

  it('returns the server row identity even when only receipt recovery succeeds', async () => {
    const a = fixture()
    a.box.onAccepted = vi.fn()
    a.receipt.mockResolvedValue({ ...missing, status: 'received', ...{ receipt_key: 'stable' } })
    await a.box.enqueue(sid, { text: 'exactly once' })
    await wait(() => expect(a.head()).toBeUndefined())
    expect(a.box.onAccepted).toHaveBeenCalledWith(sid, expect.anything(), 'exactly once', false, 'stable')
    expect(a.chat).not.toHaveBeenCalled()
  })
})

describe('references in the durable task outbox', () => {
  const ref = { session: 'source', entry: 3, start: 9, end: 11, version: 'a'.repeat(64) }
  it('preserves a staged reference across restarts and refuses stale edits from another tab', async () => {
    const a = fixture()
    await a.box.start()
    expect(await a.box.stage(sid, ref, scope)).toBe(true)
    const b = fixture(a.db)
    await b.box.start()
    expect(b.box.getSnapshot().queues.get(sid)?.staged).toEqual(ref)
    const replacement = { ...ref, end: 12 }
    expect(await a.box.stage(sid, replacement, scope, ref)).toBe(true)
    expect(await b.box.stage(sid, undefined, scope, ref)).toBe(false)
    expect(await b.box.stage(sid, ref, scope)).toBe(false)
    expect(await b.box.enqueue(sid, { text: 'keep this', citation: ref })).toBe(false)
    expect(b.box.getSnapshot().queues.get(sid)?.staged).toEqual(replacement)
    expect(b.chat).not.toHaveBeenCalled()
    expect(await b.box.stage(sid, undefined, 'another', replacement)).toBe(false)
    expect(await b.box.stage(sid, undefined, scope, replacement)).toBe(true)
  })
  it('protects the composer selection and saves the replacement before any truncation', async () => {
    const a = fixture()
    await a.box.start()
    await a.box.stage(sid, ref, scope)
    expect(await a.box.prepareEdit(sid, 'edited')).toBeUndefined()
    expect(a.head()).toMatchObject({ text: 'edited', state: 'draft' })
    expect(a.box.getSnapshot().queues.get(sid)?.staged).toEqual(ref)
    expect(a.chat).not.toHaveBeenCalled()
    await a.box.stage(sid, undefined, scope, ref)
    const id = await a.box.prepareEdit(sid, 'second')
    expect(id).toBeTruthy()
    await a.box.stage(sid, ref, scope)
    await a.box.submitEdit(sid, id!)
    expect(a.chat).not.toHaveBeenCalled()
    expect(a.box.getSnapshot().queues.get(sid)?.items[1]).toMatchObject({ text: 'second', state: 'draft' })
  })
  it('keeps a revoked citation editable and waits for an explicit retry of the new draft', async () => {
    const a = fixture()
    await a.box.start()
    a.chat.mockRejectedValueOnce(failure(404, 'source_unavailable'))
    await a.box.stage(sid, ref, scope)
    expect(await a.box.enqueue(sid, { text: 'kept', citation: ref })).toBe(true)
    await wait(() => expect(a.head()?.state).toBe('sourceUnavailable'))
    a.box.reconnect()
    await new Promise(resolve => setTimeout(resolve, 20))
    expect(a.chat).toHaveBeenCalledTimes(1)
    expect(a.head()?.state).toBe('sourceUnavailable')
    const id = a.head()!.id
    expect(a.chat).toHaveBeenCalledWith('kept', undefined, sid, undefined, expect.objectContaining({ message_id: id, citation: ref, steer: false }))
    await a.box.change(sid, id, 'draft', { text: 'kept', citation: undefined })
    expect(a.head()).toMatchObject({ text: 'kept', state: 'draft' })
    expect(a.head()?.id).not.toBe(id)
    expect(a.head()?.citation).toBeUndefined()
    expect(a.chat).toHaveBeenCalledTimes(1)
    await a.box.change(sid, a.head()!.id, 'retry')
    await wait(() => expect(a.head()).toBeUndefined())
    expect(a.chat).toHaveBeenCalledTimes(2)
    expect(a.chat).toHaveBeenLastCalledWith('kept', undefined, sid, undefined, expect.not.objectContaining({ citation: ref }))
  })
})

describe('review drafts', () => {
  const note = { id: '1', anchor: { path: 'src/main', head: 'a', revision: 'b', digest: 'd', text: '+code', context: '', next: 1 }, comment: 'Verify' }
  it('keeps an ordered, unsent review across reloads and checks the visible notes atomically', async () => {
    const a = fixture()
    await a.box.start()
    expect(await a.box.review(scope, sid, [], [note])).toBe(true)
    const b = fixture(a.db)
    await b.box.start()
    expect(b.box.getSnapshot().queues.get(sid)?.notes).toEqual([note])
    expect(await a.box.review(scope, sid, [note], [], 'review request')).toBe(true)
    expect(await b.box.review(scope, sid, [note], [], 'duplicate')).toBe(false)
    expect(a.chat).not.toHaveBeenCalled()
    expect(a.head()?.state).toBe('draft')
    expect(await b.box.reopenReview('other', sid, a.head()!.id)).toBe(false)
    expect(await a.box.reopenReview(scope, sid, a.head()!.id)).toBe(true)
    expect(a.head()).toBeUndefined()
    expect(a.box.getSnapshot().queues.get(sid)?.notes).toEqual([note])
  })
  it('sends a version guard and parks a stale draft without retrying or steering', async () => {
    const a = fixture()
    await a.box.start()
    expect(await a.box.review(scope, sid, [], [note])).toBe(true)
    expect(await a.box.review(scope, sid, [note], [], 'review request')).toBe(true)
    a.chat.mockRejectedValueOnce(failure(409, 'review_changed'))
    const id = a.head()!.id
    await a.box.change(sid, id, 'retry')
    await wait(() => expect(a.head()?.state).toBe('reviewChanged'))
    expect(a.chat).toHaveBeenCalledWith('review request', undefined, sid, undefined, expect.objectContaining({ review_revision: 'b', steer: false }))
    a.box.wake(sid, id)
    await new Promise(r => setTimeout(r, 18))
    expect(a.chat).toHaveBeenCalledTimes(1)
    expect(await a.box.reopenReview(scope, sid, id)).toBe(true)
    expect(a.box.getSnapshot().queues.get(sid)?.notes).toEqual([note])
  })
})
