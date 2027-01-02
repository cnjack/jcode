export interface SessionControl {
  session_id: string
  state: 'observer' | 'controller' | 'waiting' | 'denied' | 'occupied' | 'expired' | 'unavailable'
  host?: string
  directory?: string
  epoch: string
  owner: string
  expires_at: number
  server_time?: number
  can_resume?: boolean
  request_id?: string
  requester?: string
  request_until?: number
}
export type ControlAction = 'join' | 'status' | 'renew' | 'allow' | 'deny' | 'request' | 'recover'
type Send = (id: string, action: ControlAction, request: string | undefined, headers: Headers) => Promise<SessionControl>

// sessionStorage may be cloned by a newly opened tab. Reuse a private key
// only for an actual reload. Never put the key in history, shared preferences,
// the outbox, URLs or broadcast data.
function clientIdentity() {
  const key = 'jcode:session-controller'
  const fresh = Array.from(crypto.getRandomValues(new Uint8Array(32)), n => n.toString(16).padStart(2, '0')).join('')
  try {
    const navigation = performance.getEntriesByType?.('navigation')[0] as PerformanceNavigationTiming | undefined
    const old = navigation?.type === 'reload' && sessionStorage.getItem(key)
    if (old && /^[a-f0-9]{64}$/.test(old)) return old
    sessionStorage.setItem(key, fresh)
  } catch { /* in-memory only */ }
  return fresh
}

export class SessionControls {
  private client = ''
  private send?: Send
  private active = ''
  private views = new Map<string, SessionControl & { keepDraft?: boolean }>()
  private busy = new Map<string, Promise<SessionControl | undefined>>()
  private pending = new Set<string>()
  private listeners = new Set<() => void>()
  private revision = 0
  private supported = true
  private progress = new Map<string, number>()
  private gaps = new Set<string>()

  subscribe = (f: () => void) => {
    this.listeners.add(f)
    return () => { this.listeners.delete(f) }
  }
  version = () => this.revision
  private emit() { this.revision++; this.listeners.forEach(f => f()) }

  configure(enabled: boolean, send?: Send) {
    this.send = send
    this.supported = enabled
    if (send) this.client ||= clientIdentity()
    this.views.clear()
    this.pending.clear()
    this.progress.clear()
    this.gaps.clear()
    this.busy.clear()
    this.active = ''
    this.emit()
  }

  view(id: string) { return this.views.get(id) }
  available() { return this.supported }
  get foreground() { return this.active }
  focus(id: string) {
    this.active = id
    if (id) void this.refresh(id)
  }
  activity(id: string) { return this.progress.get(id) }
  gap(id: string) { return this.gaps.has(id) }
  dismissGap(id: string) { this.gaps.delete(id); this.emit() }
  observe(id: string, type: string) {
    if (type === 'control_changed') return this.invalidate(id)
    if (type === 'replay_gap') {
      this.gaps.add(id)
      this.emit()
      return
    }
    if (id === this.active && /^(agent_(start|text|done)|tool_(call|progress|result)|approval_request|ask_user_request)$/.test(type)) {
      const now = Date.now()
      if (now - (this.progress.get(id) ?? 0) > 2000 || type === 'agent_done') {
        this.progress.set(id, now)
        this.emit()
      }
    }
  }

  invalidate(id: string) {
    if (!id || (!this.views.has(id) && this.active !== id)) return
    if (this.busy.has(id)) this.pending.add(id)
    else void this.refresh(id)
  }

  headers(id: string) {
    const h = new Headers()
    h.set('X-Jcode-Client', this.client)
    h.set('X-Jcode-Session', id)
    const epoch = this.views.get(id)?.epoch
    if (epoch) h.set('X-Jcode-Epoch', epoch)
    return h
  }

  refresh(id: string, requested?: ControlAction): Promise<SessionControl | undefined> {
    const send = this.send
    if (!id || !send || !this.supported) return Promise.resolve(undefined)
    const existing = this.busy.get(id)
    if (existing) return existing
    const prev = this.views.get(id)
    const action = requested ?? (prev?.epoch ? 'status' : 'join')
    const headers = this.headers(id)
    if (action === 'join') headers.delete('X-Jcode-Epoch')
    const exchange = async (kind: ControlAction, proof: Headers, request?: string) => {
      const started = Date.now()
      const v = await send(id, kind, request, proof)
      if (v.session_id !== id || !v.epoch || !Number.isFinite(v.expires_at)) throw new Error('Invalid session control response')
      // Translate server durations to the local clock conservatively, using
      // request start to avoid extending a lease by the network round trip.
      return Number.isFinite(v.server_time) ? {
        ...v,
        expires_at: started + (v.expires_at - v.server_time!),
        request_until: v.request_until ? started + (v.request_until - v.server_time!) : undefined,
      } : v
    }
    const op = exchange(action, headers, prev?.request_id).then(async view => {
      if (this.busy.get(id) !== op) return undefined
      // Only a fresh response for this private window can authorize resuming.
      // Never infer ownership from a cached controller, a label, or an epoch.
      if ((action === 'join' || action === 'status') && view.state === 'expired' &&
          view.can_resume === true && this.active === id && document.visibilityState !== 'hidden') {
        this.views.set(id, view)
        const proof = this.headers(id)
        try {
          view = await exchange('recover', proof)
        } catch {
          // A concurrent takeover may have won, or our reply may have been lost.
          // Read once without replaying the decision.
          if (this.busy.get(id) !== op) return undefined
          view = await exchange('status', proof)
        }
        if (this.busy.get(id) !== op) return undefined
      }
      this.views.set(id, view)
      return view
    }).catch(() => {
      if (this.busy.get(id) === op) {
        // Recovery may have confirmed the expired owner before its reply was lost.
        // Preserve the current editor without carrying over any write proof.
        const keepDraft = this.views.get(id)?.state === 'controller' || this.draftOnly(id)
        this.views.set(id, { state: 'unavailable', session_id: id, owner: '', epoch: '', expires_at: 0, keepDraft })
        // Never retry a decision. Resolve unknown outcomes by reading state.
        if (action !== 'status' && action !== 'join') this.pending.add(id)
      }
      return undefined
    }).finally(() => {
      if (this.busy.get(id) !== op) return
      this.busy.delete(id)
      this.emit()
      if (this.pending.delete(id)) void this.refresh(id)
    })
    this.busy.set(id, op)
    this.emit()
    return op
  }

  isBusy(id: string) { return this.busy.has(id) }
  draftOnly(id: string) {
    const view = this.views.get(id)
    return (view?.state === 'unavailable' && view.keepDraft === true) ||
      (view?.state === 'controller' && !this.canWrite(id)) ||
      (view?.state === 'expired' && view.can_resume === true)
  }
  canWrite(id: string) {
    if (!this.send || !id) return true
    const view = this.views.get(id)
    return this.supported && view?.state === 'controller' && view.expires_at > Date.now()
  }

  terminal(id: string) {
    if (!id || !this.canWrite(id) || !this.send) return
    return { type: 'control', session_id: id, epoch: this.views.get(id)?.epoch, client: this.client }
  }

  // Only bind session writes. Never send a controller identity to provider
  // configuration, connection probes or third-party attachment URLs.
  async authorize(path: string, method: string, body: BodyInit | null | undefined, headers: Headers) {
    if (!this.send || method === 'GET' || method === 'HEAD') return
    const [route, query] = path.split('?')
    const task = /^\/api\/(?:tasks|sessions)\/([^/]+)(?:\/(.*))?$/.exec(route)
    let id: string | undefined
    if (task) {
      if (['control', 'sources', 'artifacts/viewed'].includes(task[2]) || route === '/api/sessions/activate') return
      id = decodeURIComponent(task[1])
    } else {
      if (!/^\/api\/(chat|approval|approval\/mode|ask|goal|stop|mode|agent|model|tool-restriction|model-state\/effort|history\/truncate|exec|git\/checkout|remote\/bind|pty(?:\/[^/]+)?)$/.test(route)) return
      const data = typeof body === 'string' ? JSON.parse(body) : {}
      id = data.task_id || data.session_id || new URLSearchParams(query).get('task_id')
      if (!id && route === '/api/remote/bind') return
      id ||= this.active
    }
    if (!id) return
    const v = this.view(id) ?? await this.refresh(id)
    if (!v || !this.canWrite(id)) {
      throw Object.assign(new Error('This session is read-only'), { status: 409, code: 'control_changed' })
    }
    this.headers(id).forEach((value, key) => headers.set(key, value))
  }
}

export const sessionControls = new SessionControls()
