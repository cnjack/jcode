import type { LineNote } from './review'
import type { ChatImage, Citation } from './types'

export interface LocalAttachment {
  name: string
  file?: File
  path?: string
}

export interface LocalMessage {
  citation?: Citation
  text: string
  images?: ChatImage[]
  files?: LocalAttachment[]
}

export type SendState = 'queued' | 'waiting' | 'sending' | 'steering' | 'unknown' | 'failed' | 'missingFile' | 'reviewChanged' | 'sourceUnavailable' | 'unavailable' | 'draft'

export interface Outgoing extends LocalMessage {
  review?: LineNote[]
  controlEpoch?: string
  id: string
  state: SendState
  fallback?: boolean
}

export interface ConversationQueue {
  notes?: LineNote[]
  staged?: Citation
  sessionId: string
  paused: boolean
  items: Outgoing[]
}

// Each edit reads the latest revision in the same IndexedDB readwrite
// transaction. A tab that receives a late response can only remove its own
// message. File objects stay in IndexedDB and never enter Redux or localStorage.
export interface OutboxStore {
  list(scope: string): Promise<ConversationQueue[]>
  update(scope: string, sessionId: string, edit: (q: ConversationQueue) => void): Promise<ConversationQueue>
}

function open(): Promise<IDBDatabase> {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open('jcode-outbox', 1)
    request.onupgradeneeded = () => {
      const store = request.result.createObjectStore('messages', { keyPath: ['scope', 'sessionId'] })
      store.createIndex('scope', 'scope')
    }
    request.onerror = () => reject(request.error)
    request.onsuccess = () => resolve(request.result)
  })
}

export const browserOutbox: OutboxStore = {
  async list(scope) {
    const db = await open()
    try {
      return await new Promise<ConversationQueue[]>((resolve, reject) => {
        const request = db.transaction('messages').objectStore('messages').index('scope').getAll(scope)
        request.onerror = () => reject(request.error)
        request.onsuccess = () => resolve(request.result)
      })
    } finally {
      db.close()
    }
  },
  async update(scope, sessionId, edit) {
    const db = await open()
    try {
      return await new Promise<ConversationQueue>((resolve, reject) => {
        const tx = db.transaction('messages', 'readwrite')
        const records = tx.objectStore('messages')
        const get = records.get([scope, sessionId])
        let queue: ConversationQueue
        tx.onabort = () => reject(tx.error)
        tx.oncomplete = () => resolve(queue)
        get.onsuccess = () => {
          queue = get.result ?? { sessionId, paused: false, items: [] }
          try {
            edit(queue)
            if (queue.items.length || queue.staged || queue.notes?.length) records.put({ ...queue, scope })
            else records.delete([scope, sessionId])
          } catch (err) {
            tx.abort()
            reject(err)
          }
        }
      })
    } finally {
      db.close()
    }
  },
}
