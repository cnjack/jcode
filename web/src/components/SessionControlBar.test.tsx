import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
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
