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
