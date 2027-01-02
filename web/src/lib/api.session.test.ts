import { afterEach, describe, expect, it, vi } from 'vitest'
import { api, clearSessionHistoryCache } from './api'

afterEach(() => {
  clearSessionHistoryCache()
  vi.unstubAllGlobals()
})

function snapshot(content: string, etag?: string) {
  return new Response(JSON.stringify([{ type: 'user', content }]), {
    headers: etag ? { ETag: etag } : {},
  })
}

describe('session history', () => {
  it('only reuses a transcript after the server confirms this exact session and revision', async () => {
    const fetch = vi.fn<typeof globalThis.fetch>()
      .mockResolvedValueOnce(snapshot('one', '"v1"'))
      .mockResolvedValueOnce(snapshot('another session'))
      .mockResolvedValueOnce(new Response(null, { status: 304, headers: { ETag: '"v1"' } }))
      .mockResolvedValueOnce(snapshot('two', '"v2"'))
      .mockResolvedValueOnce(new Response(null, { status: 304, headers: { ETag: '"v1"' } }))
      .mockResolvedValueOnce(new Response('{}', { status: 404 }))
    vi.stubGlobal('fetch', fetch)
    const first = await api.session('a')
    await api.session('b')
    expect(await api.session('a')).toBe(first)
    expect((await api.session('a'))[0].content).toBe('two')
    await expect(api.session('a')).rejects.toThrow('Invalid conversation history response')
    await expect(api.session('a')).rejects.toMatchObject({ status: 404 })
    expect(fetch.mock.calls.map(([, opts]) => new Headers(opts?.headers).get('If-None-Match')))
      .toEqual([null, null, '"v1"', '"v1"', '"v2"', '"v2"'])
  })

  it('evicts older sessions and never carries validators across login or an older server', async () => {
    const fetch = vi.fn<typeof globalThis.fetch>().mockImplementation(async () => snapshot('one', '"a"'))
    vi.stubGlobal('fetch', fetch)
    for (let id = 0; id < 9; id++) await api.session(String(id))
    await api.session('0')
    await api.session('8')
    clearSessionHistoryCache()
    fetch.mockResolvedValueOnce(snapshot('old server'))
    await api.session('8')
    await api.session('8')
    expect(fetch.mock.calls.slice(9).map(([, opts]) => new Headers(opts?.headers).get('If-None-Match')))
      .toEqual([null, '"a"', null, null])
  })

  it('does not use a late cache hit after sign out', async () => {
    const fetch = vi.fn<typeof globalThis.fetch>()
      .mockResolvedValueOnce(snapshot('old account', '"a"'))
      .mockImplementationOnce(async () => {
        clearSessionHistoryCache()
        return new Response(null, { status: 304, headers: { ETag: '"a"' } })
      })
    vi.stubGlobal('fetch', fetch)
    await api.session('one')
    await expect(api.session('one')).rejects.toThrow()
  })
})
