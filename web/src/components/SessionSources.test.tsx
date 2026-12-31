import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Provider } from 'react-redux'
import { chatActions, sessionActions, store, uiActions } from '../app/store'
import { outbox } from '../app/outbox'
import { i18n } from '../i18n'
import { api } from '../lib/api'
import { SessionSources } from './SessionSources'

const sid = 'foreground'
const scope = 'server'
const hit = { session: 'peer', title: 'Earlier task', updated: '', entry: 7, offset: 0 }
const ref = { session: 'peer', entry: 7, start: 0, end: 8, version: 'a'.repeat(64) }
const excerpt = { citation: ref, title: hit.title, role: 'assistant', timestamp: '', characters: 8, text: '甲\r\n😀原文后段' }
function open() {
  render(<Provider store={store}><SessionSources sid={sid} scope={scope} /></Provider>)
  act(() => { store.dispatch(uiActions.showHistory(sid)) })
}
async function selectPeer() {
  open()
  fireEvent.click(await screen.findByRole('button', { name: /Earlier task/ }))
  return await screen.findByLabelText('Source text') as HTMLTextAreaElement
}
beforeEach(async () => {
  await i18n.changeLanguage('en')
  Object.defineProperties(HTMLDialogElement.prototype, {
    showModal: { configurable: true, value() { this.open = true } },
    close: { configurable: true, value() { this.open = false } },
  })
  store.dispatch(chatActions.clearChat())
  store.dispatch(sessionActions.setCurrentSession(sid))
  store.dispatch(sessionActions.setProjectPath('/test'))
  store.dispatch(sessionActions.setWorkspaceKind('project'))
  vi.spyOn(outbox, 'getSnapshot').mockReturnValue({ scope, queues: new Map(), notices: new Map() })
  vi.spyOn(outbox, 'stage').mockResolvedValue(true)
  vi.spyOn(api, 'sessionSearch').mockResolvedValue({ hits: [hit], eligible: 1 })
  vi.spyOn(api, 'sessionExcerpt').mockResolvedValue(excerpt)
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  Reflect.deleteProperty(HTMLDialogElement.prototype, 'showModal')
  Reflect.deleteProperty(HTMLDialogElement.prototype, 'close')
})

describe('session references', () => {
  it('keeps the second page available on an empty first page', async () => {
    vi.mocked(api.sessionSearch).mockResolvedValueOnce({ hits: [], eligible: 240, examined: 200, next: 'next-page' })
      .mockResolvedValueOnce({ hits: [hit], eligible: 240, examined: 40 })
    open()
    fireEvent.click(await screen.findByText('Continue searching'))
    await screen.findByText('Checked 240 of 240 conversations')
    expect(api.sessionSearch).toHaveBeenLastCalledWith(sid, '', 'next-page')
    expect(outbox.stage).not.toHaveBeenCalled()
  })
  it('maps a native selection after CRLF and an emoji to the original source code points', async () => {
    const text = await selectPeer()
    text.setSelectionRange(4, 6)
    fireEvent.select(text)
    await screen.findByText('2 characters selected')
    fireEvent.click(screen.getByText('Add to draft'))
    const selected = { ...ref, start: 4, end: 6 }
    await waitFor(() => expect(outbox.stage).toHaveBeenCalledWith(sid, { ...selected, branch: false }, scope, undefined))
    expect(api.sessionExcerpt).toHaveBeenLastCalledWith(sid, { citation: selected })
  })
  it('keeps an unbound conversation in place without provisioning another workspace', async () => {
    store.dispatch(sessionActions.setWorkspaceKind('scratch'))
    await selectPeer()
    expect(screen.queryByText('Start a branch')).toBeNull()
  })
  it('ignores late preview responses after returning to the cached search results', async () => {
    vi.mocked(api.sessionExcerpt).mockResolvedValueOnce({ ...excerpt, next: 8 })
    await selectPeer()
    let finish!: (result: typeof excerpt) => void
    vi.mocked(api.sessionExcerpt).mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    fireEvent.click(screen.getByLabelText(i18n.t('historySource.next')))
    fireEvent.click(screen.getByLabelText(i18n.t('historySource.back')))
    await act(async () => finish(excerpt))
    expect(screen.queryByLabelText('Source text')).toBeNull()
    expect(screen.getByRole('button', { name: /Earlier task/ })).toBeTruthy()
  })
  it('rejects stale sources before creating a new task', async () => {
    const create = vi.spyOn(api, 'newSession')
    await selectPeer()
    vi.mocked(api.sessionExcerpt).mockRejectedValueOnce(new Error('access revoked'))
    fireEvent.click(screen.getByText('Start a branch'))
    await screen.findByRole('alert')
    expect(create).not.toHaveBeenCalled()
    expect(outbox.stage).not.toHaveBeenCalled()
  })
  it('never stages a branch into the unrelated session selected while provisioning', async () => {
    let finish!: (result: Awaited<ReturnType<typeof api.newSession>>) => void
    const create = vi.spyOn(api, 'newSession').mockImplementation(() => new Promise(resolve => { finish = resolve }))
    await selectPeer()
    fireEvent.click(screen.getByText('Start a branch'))
    await waitFor(() => expect(create).toHaveBeenCalled())
    await act(async () => {
      store.dispatch(sessionActions.setCurrentSession('other'))
      finish({ status: 'ok', session_id: 'branch', project: '/test' })
    })
    expect(store.getState().session.currentSessionId).toBe('other')
    expect(outbox.stage).not.toHaveBeenCalled()
  })
  it('only offers to return to an explicit branch origin', async () => {
    store.dispatch(chatActions.addMessage({ role: 'user', content: 'normal', citation: ref }))
    vi.mocked(api.sessionExcerpt).mockResolvedValue({ ...excerpt, citation: { ...ref, session: sid } })
    await selectPeer()
    expect(screen.queryByText('Take back to original')).toBeNull()
    act(() => { store.dispatch(chatActions.addMessage({ role: 'user', content: 'branch', citation: { ...ref, session: 'origin', branch: true } })) })
    await screen.findByText('Take back to original')
  })
})
