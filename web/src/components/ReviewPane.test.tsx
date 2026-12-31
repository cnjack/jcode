import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { i18n } from '../i18n'
import { api } from '../lib/api'
import type { ReviewSnapshot } from '../lib/review'
import { outbox } from '../app/outbox'
import { ReviewPane } from './ReviewPane'

vi.mock('../lib/api', () => ({ api: { reviewSnapshot: vi.fn() } }))
vi.mock('../app/hooks', () => ({ useAppSelector: () => false }))
vi.mock('../app/outbox', () => {
  const snapshot = { scope: 'self', queues: new Map() }
  return { outbox: { getSnapshot: () => snapshot, subscribe: () => () => {}, review: vi.fn(async () => true) } }
})

const snap: ReviewSnapshot = {
  session_id: 's', workspace: 'local', repository: 'r', branch: 'main', revision: 'v1', head: 'h', base_sha: 'b', truncated: false, checks: [],
  files: [{ path: 'a', additions: 1, deletions: 1, patch: '@@ -1 +1 @@\n-old\n+new\n', status: 'M', binary: false, truncated: false }],
}
const show = (readOnly = false) => render(<ReviewPane sid="s" readOnly={readOnly} back={vi.fn()} />)
describe('ReviewPane', () => {
  afterEach(cleanup)
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
    vi.mocked(api.reviewSnapshot).mockResolvedValue(snap)
  })

  it('leaves selectable text without submission controls when read only', async () => {
    show(true)
    expect(await screen.findByText('+new')).toBeTruthy()
    expect(screen.queryByRole('button', { name: /Comment on line/ })).toBeNull()
    expect(screen.queryByRole('textbox')).toBeNull()
    expect(outbox.review).not.toHaveBeenCalled()
  })

  it('disables incomplete snapshots', async () => {
    vi.mocked(api.reviewSnapshot).mockResolvedValue({ ...snap, truncated: true })
    show()
    await screen.findByText('+new')
    expect(screen.queryByRole('button', { name: /Comment on line/ })).toBeNull()
  })

  it('returns focus to the original row and keeps Ctrl-Enter local', async () => {
    show()
    const name = 'Comment on line +1 new'
    fireEvent.click(await screen.findByRole('button', { name }))
    const editor = await screen.findByRole('textbox')
    expect(document.activeElement).toBe(editor)
    fireEvent.change(editor, { target: { value: 'review this' } })
    fireEvent.keyDown(editor, { key: 'Enter', ctrlKey: true })
    await waitFor(() => expect(screen.queryByRole('textbox')).toBeNull())
    expect(document.activeElement).toBe(screen.getByRole('button', { name }))
    expect(outbox.review).toHaveBeenCalledWith('self', 's', [], [expect.objectContaining({ comment: 'review this' })], undefined)
  })
})
