import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Provider } from 'react-redux'
import App from './App'
import { store, uiActions } from './app/store'
import { outbox } from './app/outbox'
import { WSClient } from './lib/ws'
import { bridgeWS } from './app/wsBridge'
import { i18n } from './i18n'
import { api } from './lib/api'
import {
  clearAuthToken, getAuthToken, setAuthExpiredHandler, setAuthToken, WEB_TOKEN_KEY,
} from './lib/authToken'

// Exercise the real boot, login, catalog, workspace thunks and 401 handler.
// No product controls or sockets are needed once the shell is reached.
vi.mock('./lib/useAppUpdate', () => ({ AppUpdateProvider: () => <div>Workspace ready</div> }))
vi.mock('./components/TerminalPanel', () => ({ TerminalPanel: () => null }))
vi.mock('./app/wsBridge', () => ({ bridgeWS: vi.fn() }))

const paths: string[] = []
let required = true
let setup = true
let catalogStatus = 200
let verifyStatus = 200
let workspaceStatus = 200
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

beforeEach(async () => {
  await i18n.changeLanguage('en')
  store.dispatch(uiActions.setStartup('checking'))
  store.dispatch(uiActions.setAuthRequired(false))
  store.dispatch(uiActions.setView('chat'))
  setAuthExpiredHandler(() => store.dispatch(uiActions.setStartup('expired')))
  paths.length = 0
  required = setup = true
  catalogStatus = verifyStatus = workspaceStatus = 200
  vi.spyOn(WSClient.prototype, 'disconnect')
  vi.spyOn(outbox, 'start').mockResolvedValue(undefined)
  vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit) => {
    paths.push(url)
    const token = new Headers(init.headers).get('Authorization')
    if (url === '/api/health') return json({
      auth_required: required, needs_setup: setup, pwd: '/test', model: 'test', provider: 'test',
      version: 'test', mode: 'build', session_id: 'boot', fresh_session: true, running: false,
    })
    if (url === '/api/auth/verify') {
      return token === 'Bearer good' ? json({ ok: true }, verifyStatus) : json({ ok: false }, 401)
    }
    if (required && token !== 'Bearer good') return json({ error: 'unauthorized' }, 401)
    if (url === '/api/setup/providers') return json([], catalogStatus)
    return json({}, workspaceStatus)
  }))
})

afterEach(() => {
  cleanup()
  setAuthExpiredHandler(null)
  clearAuthToken()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  vi.clearAllMocks()
})

const mountApp = () => render(<Provider store={store}><App /></Provider>)
const phase = (expected: string) => waitFor(() => expect(store.getState().ui.startup).toBe(expected))
const login = (text: string) => {
  fireEvent.change(screen.getByLabelText('Paste access token'), { target: { value: text } })
  fireEvent.click(screen.getByRole('button', { name: 'Continue' }))
}

describe.each([true, false])('initial setup required = %s', needsSetup => {
  it.each(['disabled', 'missing', 'expired', 'valid'])('handles %s authentication first', async mode => {
    required = mode !== 'disabled'
    setup = needsSetup
    if (mode === 'valid' || mode === 'expired') setAuthToken(mode === 'valid' ? 'good' : 'stale')
    mountApp()
    const admitted = mode === 'disabled' || mode === 'valid'
    await phase(admitted ? (needsSetup ? 'setup' : 'ready') : (mode === 'expired' ? 'expired' : 'auth'))
    const prefix = ['/api/health']
    if (mode === 'valid' || mode === 'expired') prefix.push('/api/auth/verify')
    if (admitted && needsSetup) {
      await screen.findByRole('combobox', { name: 'Choose a Provider' })
      prefix.push('/api/setup/providers')
    }
    if (!admitted || needsSetup) {
      expect(paths).toEqual(prefix)
      expect(bridgeWS).not.toHaveBeenCalled()
      expect(outbox.start).not.toHaveBeenCalled()
    } else {
      await screen.findByText('Workspace ready')
      expect(paths.slice(0, prefix.length)).toEqual(prefix)
      expect(paths.some(path => path.startsWith('/api/status'))).toBe(true)
      expect(paths).not.toContain('/api/setup/providers')
      expect(bridgeWS).toHaveBeenCalledOnce()
    }
    if (!admitted) {
      expect(getAuthToken()).toBe('')
      expect(screen.getByLabelText('Paste access token')).toBe(document.activeElement)
    }
  })
})

it('keeps validation errors in the form and verifies the successful entry just once', async () => {
  mountApp()
  await phase('auth')
  login('wrong')
  expect((await screen.findByRole('alert')).textContent).toBe('Invalid token')
  expect(getAuthToken()).toBe('')
  verifyStatus = 503
  login('good')
  expect((await screen.findByRole('alert')).textContent).toContain('Check the connection')
  verifyStatus = 200
  login('  good  ')
  await screen.findByRole('combobox')
  expect(paths).toEqual(['/api/health', '/api/auth/verify', '/api/auth/verify', '/api/auth/verify', '/api/health', '/api/setup/providers'])
  expect(getAuthToken()).toBe('good')
  fireEvent.click(screen.getByRole('button', { name: 'Sign out' }))
  await phase('auth')
  expect(getAuthToken()).toBe('')
})

it('keeps saved credentials on verification failure and offers retry', async () => {
  verifyStatus = 503
  setAuthToken('good')
  mountApp()
  await screen.findByRole('button', { name: 'Retry' })
  expect(getAuthToken()).toBe('good')
  expect(paths).toEqual(['/api/health', '/api/auth/verify'])
})

it('offers retry on a failed catalog and custom entry on a genuinely empty one', async () => {
  required = false
  catalogStatus = 503
  mountApp()
  expect((await screen.findByRole('alert')).textContent).toContain('Could not load providers')
  expect(screen.queryByRole('combobox')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Sign out' })).toBeNull()
  catalogStatus = 200
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  await screen.findByRole('combobox')
  expect(screen.getByRole('status').textContent).toContain('No providers found')
  expect(screen.getByRole('option', { name: /Custom/ })).toBeTruthy()
})

it.each([true, false])('a late protected 401 supersedes startup with setup=%s', async needsSetup => {
  setAuthToken('good')
  setup = needsSetup
  workspaceStatus = catalogStatus = 401
  mountApp()
  await phase('expired')
  expect(screen.getByRole('status').textContent).toContain('expired')
  expect(getAuthToken()).toBe('')
  expect(paths.filter(p => p === '/api/health')).toHaveLength(1)
  expect(bridgeWS).toHaveBeenCalledTimes(needsSetup ? 0 : 1)
  expect(WSClient.prototype.disconnect).toHaveBeenCalledTimes(needsSetup ? 0 : 1)
  expect(outbox.start).not.toHaveBeenCalled()
})

it('reopens the same view after reauthentication and stops on a cross-tab sign out', async () => {
  setAuthToken('good')
  setup = false
  mountApp()
  await phase('ready')
  act(() => {
    store.dispatch(uiActions.setView('settings'))
    clearAuthToken()
    window.dispatchEvent(new StorageEvent('storage', { key: WEB_TOKEN_KEY }))
  })
  await phase('auth')
  login('good')
  await phase('ready')
  expect(store.getState().ui.activeView).toBe('settings')
})

it('ignores stale requests and independent cloud sign-in challenges', async () => {
  const expired = vi.fn()
  setAuthExpiredHandler(expired)
  setAuthToken('old')
  const pending = api.setupProviders()
  setAuthToken('good')
  await expect(pending).rejects.toMatchObject({ status: 401 })
  vi.mocked(fetch).mockResolvedValueOnce(json({ code: 'cloud_login_required' }, 401))
  await expect(api.createArtifactShare('id', 'file', 60)).rejects.toMatchObject({ status: 401 })
  expect(getAuthToken()).toBe('good')
  expect(expired).not.toHaveBeenCalled()
})
