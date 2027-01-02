import { describe, expect, it, vi } from 'vitest'
import { SessionControls, type SessionControl } from './sessionControl'

const grant = (epoch = 'initial'): SessionControl => ({
  session_id: 'task', state: 'controller', owner: 'Desktop', epoch, expires_at: Date.now() + 60000,
})

describe('session control', () => {
  it('anchors host deadlines to the request even when client and host clocks differ', async () => {
    const access = new SessionControls()
    access.configure(true, async () => ({
      ...grant('clock'), server_time: 1000, expires_at: 91000, request_until: 61000,
    }))
    const start = Date.now()
    await access.refresh('task')
    expect(access.canWrite('task')).toBe(true)
    expect(access.view('task')?.expires_at).toBeGreaterThanOrEqual(start + 90000)
    expect(access.view('task')?.request_until).toBeGreaterThanOrEqual(start + 60000)
  })

  it('discards a late grant even when the same transport is reused after logout', async () => {
    const access = new SessionControls()
    let release!: (v: SessionControl) => void
    const first = new Promise<SessionControl>(r => { release = r })
    const send = vi.fn(async () => ({ ...grant('current'), state: 'observer' } as SessionControl))
      .mockReturnValueOnce(first)
    access.configure(true, send)
    const old = access.refresh('task')
    access.configure(true, send)
    await access.refresh('task')
    release(grant())
    await old
    expect(access.canWrite('task')).toBe(false)
    expect(access.terminal('task')).toBeUndefined()
    expect(access.view('task')?.epoch).toBe('current')
  })

  it('keeps the client proof out of unrelated calls and drops it on a mismatched reply', async () => {
    const access = new SessionControls()
    const send = vi.fn(async () => grant())
    access.configure(true, send)
    const h = new Headers()
    await access.authorize('/api/approval', 'POST', '{"task_id":"task"}', h)
    expect(h.get('X-Jcode-Epoch')).toBe('initial')
    expect(h.get('X-Jcode-Client')).toMatch(/^[0-9a-f]{64}$/)
    for (const path of ['/api/providers', '/api/tasks/task/control', 'https://example.org/api/chat']) {
      const headers = new Headers()
      await access.authorize(path, 'POST', '{"task_id":"task"}', headers)
      expect(headers.has('X-Jcode-Client')).toBe(false)
    }
    send.mockResolvedValueOnce({ ...grant(), session_id: 'another' })
    await access.refresh('task')
    expect(access.canWrite('task')).toBe(false)
    await expect(access.authorize('/api/stop', 'POST', '{"task_id":"task"}', new Headers()))
      .rejects.toMatchObject({ status: 409 })
  })

  it('never replays a decision when the server accepted it but the reply was lost', async () => {
    const access = new SessionControls()
    const actions: string[] = []
    access.configure(true, async (_, action) => {
      actions.push(action)
      if (action === 'allow') throw new Error('disconnected')
      return actions.length === 1 ? { ...grant(), request_id: 'r' } : { ...grant('next'), state: 'observer' }
    })
    await access.refresh('task')
    await access.refresh('task', 'allow')
    await vi.waitFor(() => expect(access.view('task')?.state).toBe('observer'))
    expect(actions).toEqual(['join', 'allow', 'join'])
    expect(access.terminal('task')).toBeUndefined()
    access.observe('task', 'replay_gap')
    expect(access.gap('task')).toBe(true)
    expect(access.gap('another')).toBe(false)
  })
})

describe('returning to an idle session', () => {
  const expired = { ...grant(), state: 'expired' as const, expires_at: 1, can_resume: true }

  it('allows local drafts only for the previous controller and forgets them on handoff', async () => {
    const access = new SessionControls()
    let online = true
    let owner = true
    access.configure(true, async () => {
      if (!online) throw new Error('disconnected')
      return owner ? grant() : { ...grant('other'), state: 'observer' }
    })
    access.focus('task')
    await access.refresh('task')
    online = false
    for (let attempt = 0; attempt < 2; attempt++) {
      await access.refresh('task')
      expect(access.draftOnly('task')).toBe(true)
      expect(access.canWrite('task')).toBe(false)
      expect(access.headers('task').has('X-Jcode-Epoch')).toBe(false)
      await expect(access.authorize('/api/chat', 'POST', '{"task_id":"task"}', new Headers()))
        .rejects.toMatchObject({ code: 'control_changed' })
    }
    online = true
    owner = false
    await access.refresh('task')
    expect(access.draftOnly('task')).toBe(false)
    online = false
    await access.refresh('task')
    expect(access.draftOnly('task')).toBe(false)
    expect(access.canWrite('task')).toBe(false)
  })

  it('keeps drafting when an expired owner wakes before the network returns', async () => {
    const access = new SessionControls()
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    const actions: string[] = []
    let online = true
    access.configure(true, async (_, action) => {
      actions.push(action)
      if (!online) throw new Error('offline')
      if (actions.length === 1) return grant()
      return action === 'recover' ? grant('new') : expired
    })
    try {
      access.focus('task')
      await access.refresh('task')
      await access.refresh('task')
      expect(actions).toEqual(['join', 'status'])
      expect(access.draftOnly('task')).toBe(true)
      visibility.mockReturnValue('visible')
      online = false
      await access.refresh('task')
      expect(access.view('task')?.state).toBe('unavailable')
      expect(access.draftOnly('task')).toBe(true)
      expect(access.canWrite('task')).toBe(false)
      expect(access.headers('task').has('X-Jcode-Epoch')).toBe(false)
      online = true
      await access.refresh('task')
      expect(actions).toEqual(['join', 'status', 'status', 'join', 'recover'])
      expect(access.terminal('task')?.epoch).toBe('new')
    } finally {
      visibility.mockRestore()
    }
  })

  it('keeps the editor when both recovery and its status check lose their replies', async () => {
    const access = new SessionControls()
    const actions: string[] = []
    access.configure(true, async (_, action) => {
      actions.push(action)
      if (action === 'join') return expired
      throw new Error('offline')
    })
    access.focus('task')
    await access.refresh('task')
    expect(actions).toEqual(['join', 'recover', 'status'])
    expect(access.draftOnly('task')).toBe(true)
    expect(access.canWrite('task')).toBe(false)
    expect(access.terminal('task')).toBeUndefined()
    expect(access.headers('task').has('X-Jcode-Epoch')).toBe(false)
  })

  it('recovers only the active original window with the epoch confirmed by the host', async () => {
    const access = new SessionControls()
    const actions: string[] = []
    let release!: (v: SessionControl) => void
    const resume = new Promise<SessionControl>(r => { release = r })
    access.configure(true, async (_, action, request, headers) => {
      actions.push(action)
      if (action === 'recover') {
        expect(request).toBeUndefined()
        expect(headers.get('X-Jcode-Epoch')).toBe(expired.epoch)
        return resume
      }
      return expired
    })
    access.focus('task')
    await vi.waitFor(() => expect(actions).toEqual(['join', 'recover']))
    expect(access.canWrite('task')).toBe(false)
    const pending = access.refresh('task')
    release(grant('resumed'))
    await pending
    expect(access.canWrite('task')).toBe(true)
    expect(access.terminal('task')?.epoch).toBe('resumed')
    expect(actions).toEqual(['join', 'recover'])
  })

  it('keeps manual recovery for a different owner even if the old epoch was cached', async () => {
    const access = new SessionControls()
    const actions: string[] = []
    access.configure(true, async (_, action) => {
      actions.push(action)
      if (action === 'join') return grant()
      return { ...expired, can_resume: undefined, owner: 'someone else' }
    })
    access.focus('task')
    await access.refresh('task')
    await access.refresh('task')
    expect(access.view('task')?.state).toBe('expired')
    expect(access.canWrite('task')).toBe(false)
    expect(actions).toEqual(['join', 'status'])
  })

  it('does not reclaim a session after navigating away while status was in flight', async () => {
    const access = new SessionControls()
    const send = vi.fn(async () => expired)
    access.configure(true, send)
    access.focus('task')
    const pending = access.refresh('task')
    access.focus('')
    await pending
    expect(send).toHaveBeenCalledTimes(1)
    expect(access.canWrite('task')).toBe(false)
  })

  it('reconciles a failed heartbeat and a concurrent takeover without replaying recovery', async () => {
    const access = new SessionControls()
    const actions: string[] = []
    access.configure(true, async (_, action) => {
      actions.push(action)
      if (actions.length === 1) return grant()
      if (action === 'renew' || action === 'recover') throw new Error('control changed')
      if (action === 'join') return expired
      return { ...grant('other'), state: 'observer' }
    })
    access.focus('task')
    await access.refresh('task')
    await access.refresh('task', 'renew')
    await vi.waitFor(() => expect(access.view('task')?.state).toBe('observer'))
    expect(actions).toEqual(['join', 'renew', 'join', 'recover', 'status'])
    expect(access.terminal('task')).toBeUndefined()
  })

  it('ignores a late recovery after the user signs out', async () => {
    const access = new SessionControls()
    let release!: (v: SessionControl) => void
    const resume = new Promise<SessionControl>(r => { release = r })
    access.configure(true, async (_, action) => action === 'recover' ? resume : expired)
    access.focus('task')
    const pending = access.refresh('task')
    await vi.waitFor(() => expect(access.view('task')?.state).toBe('expired'))
    access.configure(false)
    release(grant('late'))
    await pending
    expect(access.view('task')).toBeUndefined()
  })
})
