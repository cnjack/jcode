import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { i18n } from '../../i18n'
import { CloudTab } from './CloudTab'

const mocks = vi.hoisted(() => ({
  openUrl: vi.fn<() => Promise<void>>(),
  cloudLogin: vi.fn(),
  cloudStatus: vi.fn(),
  cloudPairings: vi.fn(),
  revoke: vi.fn(),
}))

vi.mock('../../lib/useDesktop', () => ({
  openUrl: mocks.openUrl,
}))

vi.mock('../../lib/api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../lib/api')>()
  return {
    ...actual,
    api: {
      ...actual.api,
      cloudStatus: mocks.cloudStatus,
      cloudPairings: mocks.cloudPairings,
      cloudRevokePairing: mocks.revoke,
      cloudConfigSync: vi.fn().mockResolvedValue(null),
      cloudConfigSyncRequests: vi.fn().mockResolvedValue({ requests: [], devices: [] }),
      cloudSync: vi.fn().mockResolvedValue({ sync_default: false }),
      cloudLoginStatus: vi.fn().mockResolvedValue({ state: 'idle' }),
      cloudLogin: mocks.cloudLogin,
    },
  }
})

beforeEach(async () => {
  cleanup()
  vi.clearAllMocks()
  mocks.cloudStatus.mockResolvedValue({ logged_in: false })
  mocks.openUrl.mockResolvedValue()
  mocks.cloudLogin.mockResolvedValue({
    user_code: 'ABCD-EFGH',
    verification_uri: 'https://cloud.example.com/device',
    expires_at: '2099-01-01T00:00:00Z',
  })
  await i18n.changeLanguage('en')
})

describe('CloudTab login', () => {
  it('opens device authorization in the system browser and keeps a safe fallback button', async () => {
    render(<CloudTab />)

    const login = await screen.findByRole('button', { name: 'Log in to cloud' })
    fireEvent.click(login)

    await waitFor(() => {
      expect(mocks.openUrl).toHaveBeenCalledWith('https://cloud.example.com/device')
    })

    const fallback = screen.getByRole('button', { name: 'https://cloud.example.com/device' })
    fireEvent.click(fallback)
    await waitFor(() => expect(mocks.openUrl).toHaveBeenCalledTimes(2))
  })
})

describe('CloudTab approval history', () => {
  const row = { id: 'edge-1', label: 'Test browser', created_at: '2027-01-01T00:01:00Z', status: 'approved' }
  beforeEach(() => {
    mocks.cloudStatus.mockResolvedValue({ logged_in: true, state: 'online' })
    mocks.cloudPairings.mockResolvedValue({ pairings: [row] })
  })

  it('shows the approved client on reopen and revokes only after confirmation', async () => {
    mocks.revoke.mockResolvedValue({ pairings: [{ ...row, status: 'revoked' }] })
    const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
    try {
      const first = render(<CloudTab />)
      await screen.findByText('Test browser')
      first.unmount()
      render(<CloudTab />)
      const revoke = await screen.findByRole('button', { name: 'Revoke' })
      fireEvent.click(revoke)
      expect(mocks.revoke).not.toHaveBeenCalled()
      fireEvent.click(revoke)
      await screen.findByText(/^Revoked/)
      expect(mocks.revoke).toHaveBeenCalledWith('edge-1')
      expect(screen.queryByRole('button', { name: 'Revoke' })).toBeNull()
    } finally {
      confirm.mockRestore()
    }
  })

  it.each(['failure', 'empty'])('ignores an older %s response after a successful retry', async (result) => {
    let finish!: () => void
    mocks.cloudPairings.mockRejectedValueOnce(new Error('unavailable'))
      .mockImplementationOnce(() => new Promise((resolve, reject) => {
        finish = () => result === 'failure' ? reject(new Error('late failure')) : resolve({ pairings: [] })
      }))
    render(<CloudTab />)
    const retry = (await screen.findByRole('alert')).querySelector('button')!
    fireEvent.click(retry)
    await waitFor(() => expect(mocks.cloudPairings).toHaveBeenCalledTimes(2))
    fireEvent.click(retry)
    await screen.findByText('Test browser')
    await act(async () => finish())
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.getByRole('button', { name: 'Revoke' })).toBeTruthy()
  })

  it('distinguishes unavailable history from an empty list', async () => {
    mocks.cloudPairings.mockRejectedValueOnce(new Error('unavailable'))
    render(<CloudTab />)
    const alert = await screen.findByRole('alert')
    expect(screen.queryByText('No clients have requested approval yet.')).toBeNull()
    fireEvent.click(alert.querySelector('button')!)
    await screen.findByText('Test browser')
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
