import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { Provider } from 'react-redux'
import { chatActions, store } from '../app/store'
import { i18n } from '../i18n'
import { api } from '../lib/api'
import { TaskActivity } from './TaskActivity'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  store.dispatch(chatActions.clearChat())
})

it('offers retry when an empty session cannot fetch its tasks', async () => {
  await i18n.changeLanguage('en')
  const load = vi.spyOn(api, 'activities')
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce([{
      id: 'a', kind: 'subagent', name: 'review', sequence: 1, status: 'running', started: '2026-01-02T11:00:00Z',
    }])
  render(<Provider store={store}><TaskActivity session="one" /></Provider>)
  fireEvent.click(await screen.findByRole('button', { name: /retry/i }))
  await waitFor(() => expect(store.getState().chat.activities[0]?.id).toBe('a'))
  expect(load).toHaveBeenCalledTimes(2)
  expect(screen.queryByText(/retry/i)).toBeNull()
})
