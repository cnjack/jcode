import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen } from '@testing-library/react'
import { Provider } from 'react-redux'
import { store } from '../app/store'
import { outbox } from '../app/outbox'
import { i18n } from '../i18n'
import { sessionControls as controls, type SessionControl } from '../lib/sessionControl'
import { DesktopControlStatus, SessionControlBar } from './SessionControlBar'

beforeEach(async () => {
  await i18n.changeLanguage('en')
  vi.spyOn(controls, 'refresh').mockResolvedValue(undefined)
  vi.spyOn(outbox, 'wake').mockImplementation(() => {})
})

afterEach(() => {
  cleanup()
  controls.configure(true)
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function setup(overrides: Partial<SessionControl> = {}, desktop = true) {
  vi.spyOn(controls, 'view').mockReturnValue({
    session_id: 'chat', state: 'controller', host: 'mac', directory: '/folder',
    owner: 'me', epoch: '1', expires_at: Date.now() + 60000, ...overrides,
  })
  return render(
    <Provider store={store}>
      {desktop && <DesktopControlStatus id="chat" />}
      <SessionControlBar id="chat" visible desktop={desktop} />
    </Provider>,
  ).container
}

describe('session status in the desktop title bar', () => {
  it('keeps normal control in the title row with the workspace available on hover', () => {
    const container = setup()
    expect(container.querySelector('section[data-session-control]')).toBeNull()
    expect(screen.getByTitle('mac · /folder').textContent).toContain(i18n.t('handoff.you'))
  })

  it('retains approval actions for a pending handoff', () => {
    const container = setup({ request_id: 'request', requester: 'phone' })
    expect(container.querySelector('span[data-session-control]')).toBeNull()
    expect(screen.getByRole('button', { name: i18n.t('handoff.allow') })).toBeTruthy()
    expect(screen.getByRole('button', { name: i18n.t('handoff.deny') })).toBeTruthy()
  })

  it('retains the request action while observing', () => {
    setup({ state: 'observer', owner: 'phone' })
    expect(screen.getByRole('button', { name: i18n.t('handoff.request') })).toBeTruthy()
  })

  it('retains the full warning on a replay gap', () => {
    vi.spyOn(controls, 'gap').mockReturnValue(true)
    setup()
    expect(screen.getByText(i18n.t('handoff.gap'))).toBeTruthy()
  })

  it('keeps the full status on the web', () => {
    expect(setup({}, false).querySelector('section[data-control="controller"]')).toBeTruthy()
  })
})

describe('desktop wake after missing heartbeats', () => {
  it.each(['visibilitychange', 'pageshow', 'focus', 'online'])('resumes on %s without waiting for another tick', async event => {
    vi.mocked(controls.refresh).mockRestore()
    vi.useFakeTimers()
    const actions: string[] = []
    const original: SessionControl = {
      session_id: 'chat', state: 'controller', owner: 'mac', epoch: 'first', expires_at: Date.now() + 90000,
    }
    controls.configure(true, async (_, action) => {
      actions.push(action)
      if (action === 'join') return original
      if (action === 'recover') return { ...original, epoch: 'next', expires_at: Date.now() + 90000 }
      return { ...original, state: 'expired', can_resume: true }
    })
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    const { container } = render(
      <Provider store={store}>
        <DesktopControlStatus id="chat" />
        <SessionControlBar id="chat" visible desktop />
      </Provider>,
    )
    await act(async () => { await controls.refresh('chat') })
    vi.setSystemTime(Date.now() + 13 * 60 * 60 * 1000)
    await act(async () => { await controls.refresh('chat') })
    expect(controls.canWrite('chat')).toBe(false)
    expect(actions).toEqual(['join', 'status'])
    visibility.mockReturnValue('visible')
    await act(async () => {
      const target = event === 'visibilitychange' ? document : window
      target.dispatchEvent(new Event(event))
    })
    expect(actions).toEqual(['join', 'status', 'status', 'recover'])
    expect(controls.canWrite('chat')).toBe(true)
    expect(container.querySelector('span[data-control="controller"]')).toBeTruthy()
    expect(screen.queryByRole('button', { name: i18n.t('handoff.recover') })).toBeNull()
  })
})
