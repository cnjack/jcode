import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { Provider } from 'react-redux'
import { store } from '../app/store'
import { i18n } from '../i18n'
import { api } from '../lib/api'
import type { SessionSpending } from '../lib/types'
import { SpendingPanel, useSessionSpending } from './SessionSpending'

const initial: SessionSpending = {
  total: 3300, reported: 3300, estimated: 0, unknown: 1, unpriced: 4, priced_usd: 0,
  calls: 4, limit: 3300, reserved: 0, recent: [{
    model: 'custom', source: 'subagent', status: 'failed', basis: 'unknown', total: 0,
    prompt: 0, completion: 0, cached: 0, ts: 1,
  }],
}
beforeEach(async () => { await i18n.changeLanguage('en') })
afterEach(() => { cleanup(); vi.restoreAllMocks() })

it('labels an unknown request without inventing zero usage or a free price and recovers from a failed save', async () => {
  const publish = vi.fn()
  const cleared = { ...initial, limit: 0 }
  vi.spyOn(api, 'sessionSpending').mockResolvedValueOnce(initial).mockResolvedValueOnce(initial).mockResolvedValue(cleared)
  const save = vi.spyOn(api, 'setSessionLimit').mockRejectedValueOnce(new Error('disk full')).mockResolvedValueOnce(cleared)
  render(<Provider store={store}><SpendingPanel session="session-a" publish={publish} /></Provider>)
  expect(await screen.findByRole('status')).toBeTruthy()
  expect(screen.getByText(/4 unpriced/)).toBeTruthy()
  expect(screen.queryByText(/\$0/)).toBeNull()
  fireEvent.click(screen.getByText(/Latest requests/))
  expect(screen.getByText('Unknown · Failed')).toBeTruthy()
  const input = screen.getByLabelText('Session token limit')
  fireEvent.click(screen.getByText('Session token limit', { selector: 'summary' }))
  const button = screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement
  for (const value of ['', '-2', '1.5', '1e4', '9007199254740992']) {
    fireEvent.change(input, { target: { value } })
    expect(button.disabled).toBe(true)
  }
  fireEvent.change(input, { target: { value: '0' } })
  fireEvent.click(button)
  expect(await screen.findByRole('alert')).toBeTruthy()
  expect(screen.getByRole('status')).toBeTruthy()
  fireEvent.click(button)
  await waitFor(() => expect(screen.queryByRole('status')).toBeNull())
  expect(save).toHaveBeenCalledWith('session-a', 0)
  expect(publish).toHaveBeenCalledWith(cleared)
})

function Preview({ id }: { id: string }) {
  const spending = useSessionSpending(id)
  return <span>{spending?.label ?? 'no budget'}</span>
}

it('removes the old budget immediately when switching to an uncapped session', async () => {
  vi.spyOn(api, 'sessionSpending').mockResolvedValueOnce(initial).mockResolvedValueOnce({ ...initial, limit: 0 })
  const { rerender } = render(<Provider store={store}><Preview id="a" /></Provider>)
  expect(await screen.findByText(/100%/)).toBeTruthy()
  rerender(<Provider store={store}><Preview id="b" /></Provider>)
  expect(await screen.findByText('no budget')).toBeTruthy()
  expect(api.sessionSpending).toHaveBeenCalledWith('b')
})
