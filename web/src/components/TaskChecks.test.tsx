import { afterEach, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { Provider } from 'react-redux'
import { chatActions, store } from '../app/store'
import { i18n } from '../i18n'
import { api } from '../lib/api'
import type { CheckReport } from '../lib/types'
import { TaskChecks } from './TaskChecks'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  store.dispatch(chatActions.clearChat())
})

const report: CheckReport = {
  id: 'first', directory: '/project', policy: 'p', blocked: true, can_retry: true,
  results: [{ name: 'lint', required: true, source: 'user', status: 'failed', duration_ms: 300 }],
}

it('keeps local logs on demand and posts only the current report id', async () => {
  await i18n.changeLanguage('en')
  const later: CheckReport = { ...report, id: 'second', blocked: false, results: [{ ...report.results[0], status: 'passed' }] }
  const get = vi.spyOn(api, 'taskChecks')
    .mockResolvedValueOnce(report)
    .mockResolvedValueOnce({ ...report, results: [{ ...report.results[0], log: '<b>local</b>' }] })
    .mockResolvedValue(later)
  const post = vi.spyOn(api, 'retryTaskChecks').mockResolvedValue(later)
  const el = render(<Provider store={store}><TaskChecks session="one" /></Provider>)
  fireEvent.click(await screen.findByRole('button', { name: /Blocked by lint/ }))
  expect(get).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByText('Show local logs'))
  expect((await screen.findByText('<b>local</b>')).tagName).toBe('PRE')
  expect(el.container.querySelector('b')).toBeNull()
  expect(get.mock.calls[1].slice(0, 2)).toEqual(['one', 'first'])
  fireEvent.click(screen.getByText('Run checks again'))
  await screen.findByText('Passed')
  expect(post.mock.calls).toEqual([['one', 'first']])
  expect(screen.queryByText('<b>local</b>')).toBeNull()
})

it('does not add controls without evidence or let a reader recheck', async () => {
  await i18n.changeLanguage('en')
  const get = vi.spyOn(api, 'taskChecks').mockResolvedValueOnce(null).mockResolvedValue(report)
  const view = render(<Provider store={store}><TaskChecks key="a" session="a" /></Provider>)
  await waitFor(() => expect(get).toHaveBeenCalledOnce())
  expect(view.container.childElementCount).toBe(0)
  view.rerender(<Provider store={store}><TaskChecks key="b" session="b" readOnly /></Provider>)
  fireEvent.click(await screen.findByRole('button', { name: /Blocked by lint/ }))
  expect(screen.queryByText('Run checks again')).toBeNull()
})
