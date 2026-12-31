import type { LineNote } from '../lib/review'
import { api, isAPIError } from '../lib/api'
import { sessionControls } from '../lib/sessionControl'
import { browserOutbox } from '../lib/outboxStore'
import type { LocalMessage, OutboxStore, Outgoing, ConversationQueue, SendState } from '../lib/outboxStore'
import { droppedFilePrompt } from 'jcode-ui/product'

type Notice = 'received' | 'steered' | 'nextTurn' | 'fallback' | 'storage' | 'changed'
interface Snapshot {
  scope: string
  queues: Map<string, ConversationQueue>
  notices: Map<string, Notice>
}

function messageId() {
  // getRandomValues also works in a browser connected to a LAN server.
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('')
}

function sameReference(a: LocalMessage['citation'], b: LocalMessage['citation']) {
  return a?.session === b?.session && a?.entry === b?.entry && a?.start === b?.start &&
    a?.end === b?.end && a?.version === b?.version && !!a?.branch === !!b?.branch
}

function first(q?: ConversationQueue) {
  return q?.items.find(item => item.state !== 'draft')
}

export function editable(state: SendState) {
  return !['sending', 'steering', 'unknown'].includes(state)
}

type Transport = Pick<typeof api, 'deliveryScope' | 'receipt' | 'chat' | 'uploadTaskFile'>

// One controller for all sessions. The foreground view only selects a queue.
// A durable row remains the source of truth until the original server confirms
// receipt. Neither rendering agent_done nor switching sessions starts a POST.
export class Outbox {
  private snapshot: Snapshot = { scope: '', queues: new Map(), notices: new Map() }
  private listeners = new Set<() => void>()
  private running = new Set<string>()
  private again = new Set<string>()
  private offers = new Map<string, string>()
  private timers = new Map<string, ReturnType<typeof setTimeout>>()
  private delays = new Map<string, number>()
  private generation = 0
  private channel?: BroadcastChannel
  private startup?: Promise<void>
  onAccepted?: (sessionId: string, message: Outgoing, content: string, live: boolean, key: string) => void

  constructor(private db: OutboxStore, private transport: Transport) {}

  getSnapshot = () => this.snapshot
  subscribe = (listener: () => void) => {
    this.listeners.add(listener)
    return () => { this.listeners.delete(listener) }
  }

  private publish(change: Partial<Snapshot>) {
    this.snapshot = { ...this.snapshot, ...change }
    this.listeners.forEach(fn => fn())
  }

  private notice(sid: string, value: Notice) {
    const notices = new Map(this.snapshot.notices).set(sid, value)
    this.publish({ notices })
    setTimeout(() => {
      if (this.snapshot.notices.get(sid) !== value) return
      const next = new Map(this.snapshot.notices)
      next.delete(sid)
      this.publish({ notices: next })
    }, 4000)
  }

  start() {
    if (this.snapshot.scope) return Promise.resolve()
    const generation = this.generation
    this.startup ??= (async () => {
      const { scope } = await this.transport.deliveryScope()
      if (!scope) throw new Error('Delivery identity unavailable')
      const rows = await this.db.list(scope)
      if (generation !== this.generation) return
      if (typeof BroadcastChannel !== 'undefined') {
        this.channel = new BroadcastChannel('jcode-outbox-' + scope)
        this.channel.onmessage = () => { void this.refresh(scope) }
      }
      this.publish({ scope, queues: new Map(rows.map(row => [row.sessionId, row])) })
      this.reconnect()
    })().finally(() => { if (this.generation === generation) this.startup = undefined })
    return this.startup
  }

  stop() {
    ++this.generation
    this.startup = undefined
    this.channel?.close()
    this.channel = undefined
    this.timers.forEach(timer => clearTimeout(timer))
    this.timers.clear()
    this.delays.clear()
    this.again.clear()
    this.offers.clear()
    this.publish({ scope: '', queues: new Map(), notices: new Map() })
  }

  reconnect = () => {
    for (const sid of this.snapshot.queues.keys()) this.wake(sid)
  }

  private async refresh(scope: string) {
    const rows = await this.db.list(scope)
    if (this.snapshot.scope !== scope) return
    this.publish({ queues: new Map(rows.map(row => [row.sessionId, row])) })
  }

  private async update(sid: string, edit: (q: ConversationQueue) => void, scope = this.snapshot.scope) {
    if (!scope || scope !== this.snapshot.scope) return
    const row = await this.db.update(scope, sid, edit).catch(() => {
      if (this.snapshot.scope === scope) this.notice(sid, 'storage')
      return undefined
    })
    if (!row) return
    if (scope !== this.snapshot.scope) return
    const queues = new Map(this.snapshot.queues)
    if (row.items.length || row.staged || row.notes?.length) queues.set(sid, row)
    else queues.delete(sid)
    this.publish({ queues })
    this.channel?.postMessage(sid)
    return row
  }

  // All edits compare against the exact notes displayed in this tab. Saving a
  // review draft moves the notes in the same transaction without sending.
  async review(scope: string, sid: string, expected: LineNote[], notes: LineNote[], draft?: string) {
    if (!sid || !scope || this.snapshot.scope !== scope || notes.length > 20) return false
    let saved = false
    const row = await this.update(sid, q => {
      if (JSON.stringify(q.notes ?? []) !== JSON.stringify(expected)) return
      if (draft) {
        const version = expected[0]?.anchor.revision
        if (!version || expected.some(n => n.anchor.revision !== version)) return
        q.items.push({ id: messageId(), state: 'draft', text: draft, review: expected })
        delete q.notes
      } else {
        q.notes = notes
      }
      saved = true
    }, scope)
    if (row && !saved) this.notice(sid, 'changed')
    return !!row && saved
  }

  async reopenReview(scope: string, sid: string, id: string) {
    let restored = false
    const row = await this.update(sid, q => {
      const item = q.items.find(m => m.id === id)
      if (!item?.review || !editable(item.state) || q.notes?.length) return
      q.notes = item.review
      q.items = q.items.filter(m => m !== item)
      restored = true
    }, scope)
    if (row && !restored) this.notice(sid, 'changed')
    if (restored) this.wake(sid)
    return !!row && restored
  }

  async stage(sid: string, citation: LocalMessage['citation'], scope: string, expected?: LocalMessage['citation']): Promise<boolean> {
    if (!scope || !sid || scope !== this.snapshot.scope) return false
    let saved = false
    const row = await this.update(sid, q => {
      if (!sameReference(q.staged, expected)) return
      q.staged = citation
      saved = true
    }, scope)
    if (row && !saved) this.notice(sid, 'changed')
    return !!row && saved
  }

  // Save the replacement before truncating anything. A staged source belongs
  // to the composer. Conflicting edits stay as separate, unsent drafts.
  async prepareEdit(sid: string, text: string) {
    const generation = this.generation
    await this.start()
    if (!sid || this.generation !== generation) return
    const id = messageId()
    const row = await this.update(sid, q => {
      q.items.push({ id, text, state: 'draft' })
    })
    if (!row) return
    if (row.staged || first(row)) {
      this.notice(sid, 'changed')
      return
    }
    return id
  }

  async submitEdit(sid: string, id: string) {
    const controlEpoch = sessionControls.view(sid)?.epoch
    let queued = false
    const row = await this.update(sid, q => {
      const draft = q.items.find(m => m.id === id && m.state === 'draft')
      if (q.staged || first(q) || !draft) return
      draft.state = 'queued'
      draft.controlEpoch = controlEpoch
      queued = true
    })
    if (row && !queued) this.notice(sid, 'changed')
    if (row && queued) this.wake(sid)
  }

  async enqueue(sid: string, message: LocalMessage, draft = false) {
    const controlEpoch = sessionControls.view(sid)?.epoch
    const generation = this.generation
    try {
      await this.start()
      if (!sid || generation !== this.generation) return false
      const item: Outgoing = { ...message, id: messageId(), state: draft ? 'draft' : 'queued', controlEpoch }
      let saved = false
      const row = await this.update(sid, q => {
        // A second window may have changed the selection while this editor
        // was open. Never silently attach a different reference.
        if (!sameReference(q.staged, message.citation)) return
        q.items.push(item)
        delete q.staged
        saved = true
      })
      if (row && !saved) this.notice(sid, 'changed')
      if (!row || !saved) return false
      if (!draft) this.wake(sid)
      return true
    } catch {
      this.notice(sid, 'storage')
      return false
    }
  }

  async pause(sid: string, paused: boolean) {
    const row = await this.update(sid, q => { q.paused = paused })
    if (row && !paused) this.wake(sid)
    return !!row
  }

  // A send is claimed in the same IndexedDB transaction as the state
  // change. Never race a pending POST or an uncertain receipt with DELETE.
  async prepareDelete(sid: string) {
    let result: 'busy' | 'paused' | 'ready' = 'busy'
    const row = await this.update(sid, q => {
      if (q.items.some(item => !editable(item.state))) return
      result = q.paused ? 'paused' : 'ready'
      q.paused = true
    })
    return row ? result as 'busy' | 'paused' | 'ready' : 'storage'
  }

  async clear(sid: string) {
    return !!await this.update(sid, q => { q.items = []; delete q.staged; delete q.notes })
  }

  async change(sid: string, id: string, action: 'retry' | 'remove' | 'draft', replacement?: LocalMessage) {
    const controlEpoch = sessionControls.view(sid)?.epoch
    await this.update(sid, q => {
      const item = q.items.find(m => m.id === id)
      if (!item || !editable(item.state)) return
      if (action === 'remove') q.items = q.items.filter(m => m !== item)
      else {
        if (replacement) Object.assign(item, replacement, { id: messageId() })
        item.state = action === 'draft' ? 'draft' : 'queued'
        item.controlEpoch = controlEpoch
        item.fallback = false
      }
    })
    this.wake(sid)
  }

  // The server checks readiness. The timer only reconciles missed WS frames,
  // failed connections and lost acknowledgements. It never authorizes a send.
  private reconcile(sid: string) {
    if (this.timers.has(sid) || !this.snapshot.scope) return
    const wait = this.delays.get(sid) ?? 2000
    this.delays.set(sid, Math.min(30000, 2 * wait))
    this.timers.set(sid, setTimeout(() => {
      this.timers.delete(sid)
      this.wake(sid)
    }, wait))
  }

  wake(sid: string, steerId?: string) {
    const { scope, queues } = this.snapshot
    if (!scope || !queues.has(sid)) return
    if (this.running.has(sid)) {
      if (steerId) this.offers.set(sid, steerId)
      this.again.add(sid)
      return
    }
    this.running.add(sid)
    const run = () => this.deliver(scope, sid, steerId)
    const task = globalThis.navigator?.locks
      ? navigator.locks.request('jcode-send-' + scope + '-' + sid, run)
      : run()
    void task.catch(() => {
      if (scope === this.snapshot.scope) this.notice(sid, 'storage')
    }).finally(() => {
      this.running.delete(sid)
      const offer = this.offers.get(sid)
      this.offers.delete(sid)
      if (this.again.delete(sid)) this.wake(sid, offer)
    })
  }

  private async deliver(scope: string, sid: string, steerId?: string) {
    // Re-read after acquiring the cross-tab lock. A preceding tab may have
    // acknowledged, edited or paused the head while this tab was waiting.
    await this.refresh(scope)
    const q = this.snapshot.queues.get(sid)
    const head = first(q)
    if (!head || scope !== this.snapshot.scope) return
    const { id } = head
    const pending = !editable(head.state)
    if ((!pending && q?.paused) || ['failed', 'missingFile', 'unavailable', 'sourceUnavailable', 'reviewChanged'].includes(head.state)) return
    const steer = id === steerId && !pending && !head.review && !head.citation && !head.files?.length && !head.images?.length && !head.text.startsWith('/')
    const transition = (state: SendState, fallback = false) => this.update(sid, row => {
      const item = first(row)
      if (item?.id !== id) return
      item.state = state
      if (state === 'missingFile') {
        for (const attachment of item.files ?? []) {
          if (attachment.file) delete attachment.path
        }
      }
      if (fallback) item.fallback = true
    }, scope)
    let content = head.text
    let receiptKey = id
    const accept = async (steered: boolean, live: boolean) => {
      if (scope !== this.snapshot.scope) return
      this.onAccepted?.(sid, head, content, live, receiptKey)
      const row = await this.update(sid, queue => {
        queue.items = queue.items.filter(m => m.id !== id)
      }, scope)
      if (!row) return
      this.delays.delete(sid)
      clearTimeout(this.timers.get(sid))
      this.timers.delete(sid)
      this.notice(sid, steered ? 'steered' : head.fallback ? 'nextTurn' : 'received')
      if (first(row)) this.again.add(sid)
    }
    const restoreDraft = async () => {
      const next = await transition('draft')
      if (next && first(next)) this.again.add(sid)
      this.notice(sid, 'changed')
    }
    let posting = false
    try {
      const receipt = await this.transport.receipt(sid, id)
      if (this.snapshot.scope !== scope) return
      if (receipt.scope !== scope) {
        this.stop()
        return
      }
      receiptKey = receipt.receipt_key || id
      if (receipt.status === 'received') return await accept(receipt.steered, false)
      if (receipt.status !== 'missing') throw new Error('Unrecognized receipt')
      // A second tab can see the same durable queue. It may reconcile a
      // receipt but may never submit a message prepared by a prior owner.
      const epoch = sessionControls.view(sid)?.epoch
      if (head.controlEpoch && epoch && head.controlEpoch !== epoch) return await restoreDraft()
      if (!sessionControls.canWrite(sid)) return
      if (q?.paused || (!steer && !receipt.ready)) {
        if (head.state !== 'waiting') await transition('waiting', head.state === 'steering')
        if (!q?.paused) this.reconcile(sid)
        return
      }
      let claimed = false
      const claimedRow = await this.update(sid, row => {
        const item = first(row)
        if (row.paused || item?.id !== id || item.state !== head.state) return
        item.state = steer ? 'steering' : 'sending'
        claimed = true
      }, scope)
      if (!claimedRow || !claimed || this.snapshot.scope !== scope) return

      const files: string[] = []
      for (const [index, attachment] of (head.files ?? []).entries()) {
        let path = attachment.path
        if (!path && attachment.file) {
          const uploaded = await this.transport.uploadTaskFile(sid, attachment.file)
          path = uploaded.path
          const saved = await this.update(sid, row => {
            const current = first(row)
            if (current?.id !== id || !current.files) return
            current.files[index].path = uploaded.path
          }, scope)
          if (!saved || first(saved)?.id !== id) return
        }
        if (!path) {
          await transition('missingFile')
          return
        }
        files.push(path)
      }
      if (this.snapshot.scope !== scope) return
      content = [head.text, ...files.map(droppedFilePrompt)].filter(Boolean).join('\n\n')
      if (head.controlEpoch && (head.controlEpoch !== sessionControls.view(sid)?.epoch || !sessionControls.canWrite(sid))) {
        return await restoreDraft()
      }
      posting = true
      const response = await this.transport.chat(content, undefined, sid, head.images, {
        scope, message_id: id, steer, files, ...(head.citation && { citation: head.citation }),
        ...(head.review?.length && { review_revision: head.review[0].anchor.revision }),
      })
      if (response.session_id !== sid || !['processing', 'received'].includes(response.status)) {
        throw new Error('Unrecognized acknowledgement')
      }
      await accept(!!response.steered, response.status === 'processing')
    } catch (error) {
      if (this.snapshot.scope !== scope) return
      if (isAPIError(error)) {
        if (error.status === 401 || error.code === 'scope_changed') {
          this.stop()
          return
        }
        if (!posting && pending) {
          await transition('unknown', steer)
          this.reconcile(sid)
          return
        }
        if (posting && (error.status ?? 0) >= 500) {
          // Intermediaries can return 5xx after forwarding the request.
          // Check once before exposing a definitive failure to edit.
          const status = await this.transport.receipt(sid, id).catch(() => undefined)
          if (!status || status.scope !== scope || !['missing', 'received'].includes(status.status)) {
            await transition('unknown', steer)
            this.reconcile(sid)
            return
          }
          if (status.status === 'received') return await accept(status.steered, false)
        }
        if (error.status === 409 && (error.code === 'busy' || error.code === 'next_turn' || !error.code)) {
          await transition('waiting', steer)
          if (steer) this.notice(sid, 'fallback')
          this.reconcile(sid)
          return
        }
        if (error.code === 'review_changed') await transition('reviewChanged')
        else if (error.code === 'source_unavailable') await transition('sourceUnavailable')
        else if (error.code === 'attachment_missing') await transition('missingFile')
        else if (error.code === 'unavailable') await transition('unavailable')
        else await transition('failed')
        return
      }
      // Cannot tell whether a POST arrived. Even manual reconnect goes
      // through GET receipt before the same message id can be retried.
      await transition(posting || pending ? 'unknown' : 'queued', steer)
      this.reconcile(sid)
    }
  }
}

export const outbox = new Outbox(browserOutbox, api)
