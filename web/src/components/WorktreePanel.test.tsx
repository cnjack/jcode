import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { i18n } from '../i18n'
import { api } from '../lib/api'
import { outbox } from '../app/outbox'
import { openWorktree } from '../app/store'
import { WorktreePanel } from './WorktreePanel'

vi.mock('../lib/api', () => ({ api: { worktrees: vi.fn(), worktreeAction: vi.fn(), worktreeChanges: vi.fn() } }))
vi.mock('../app/outbox', () => ({ outbox: { getSnapshot: () => ({ scope: 'local' }), enqueue: vi.fn() } }))
vi.mock('../app/hooks', () => ({
  useAppSelector: (pick: (s: unknown) => unknown) => pick({ chat: { isRunning: false }, session: { projectPath: '/original' } }),
}))
vi.mock('../app/store', () => ({
  openWorktree: vi.fn(),
  store: {
    getState: () => ({ chat: { timeline: [
      { kind: 'message', data: { role: 'user', content: 'prior question' } },
      { kind: 'message', data: { role: 'system', content: 'hidden' } },
      { kind: 'tool', data: { role: 'assistant', content: 'tool result' } },
    ] } }),
    dispatch: () => ({ unwrap: async () => 'new-session' }),
  },
}))

const row = { id: 'one', source: '/original', path: '/task', branch: 'experiment', owner: 'alice', base: 'sha', created: 'now', archived: false }
const plan = { branch: 'main', base: 'sha', staged: 2, unstaged: 1, untracked: 3 }
function show() {
  render(<WorktreePanel session="s1" close={vi.fn()} />)
  // jsdom does not implement showModal.
  document.querySelector('dialog')!.open = true
}

describe('Isolated task picker', () => {
  afterEach(cleanup)
  beforeEach(async () => {
    await i18n.changeLanguage('en')
    vi.clearAllMocks()
    vi.mocked(api.worktrees).mockResolvedValue({ plan, trees: [row] })
    vi.mocked(api.worktreeAction).mockResolvedValue(row)
  })

  it('shows omitted edits and leaves the original conversation behind by default', async () => {
    show()
    await screen.findByText(/Staged 2 · Unstaged 1 · Untracked 3/)
    expect(screen.queryByDisplayValue(/prior question/)).toBeNull()
    fireEvent.change(screen.getByPlaceholderText('New branch (optional)'), { target: { value: ' experiment ' } })
    fireEvent.click(screen.getByText('Create isolated task'))
    await waitFor(() => expect(openWorktree).toHaveBeenCalledWith({ expectedSessionId: 's1', projectPath: '/task' }))
    expect(api.worktreeAction).toHaveBeenCalledWith('s1', { action: 'create', base: 'sha', branch: 'experiment' })
    expect(outbox.enqueue).not.toHaveBeenCalled()
  })

  it('only carries edited user-visible text to the new session as a draft', async () => {
    show()
    fireEvent.click(await screen.findByRole('checkbox'))
    const draft = screen.getByDisplayValue(/prior question/) as HTMLTextAreaElement
    expect(draft.value).toBe('user\nprior question')
    fireEvent.change(draft, { target: { value: 'my approved context' } })
    fireEvent.click(screen.getByText('Create isolated task'))
    await waitFor(() => expect(outbox.enqueue).toHaveBeenCalledWith('new-session', { text: 'my approved context' }, true))
  })

  it('leaves failed creation in place and never dispatches work to the source', async () => {
    vi.mocked(api.worktreeAction).mockRejectedValueOnce(new Error('branch occupied'))
    show()
    fireEvent.click(await screen.findByText('Create isolated task'))
    expect((await screen.findByRole('alert')).textContent).toBe('branch occupied')
    expect(openWorktree).not.toHaveBeenCalled()
    expect(outbox.enqueue).not.toHaveBeenCalled()
  })

  it('does not switch when creation finishes after dismissal', async () => {
    let finish!: (record: typeof row) => void
    vi.mocked(api.worktreeAction).mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    show()
    fireEvent.click(await screen.findByText('Create isolated task'))
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    finish(row)
    await waitFor(() => expect((screen.getByText('Create isolated task') as HTMLButtonElement).disabled).toBe(false))
    expect(openWorktree).not.toHaveBeenCalled()
  })

  it('shows expired reviews and disables acceptance for binary files', async () => {
    vi.mocked(api.worktrees).mockResolvedValue({ plan, trees: [{ ...row, review: 'older' }] })
    vi.mocked(api.worktreeChanges).mockResolvedValue({
      session_id: 's1', workspace: '/task', repository: '/original', head: 'abc', base_sha: 'sha',
      branch: row.branch, revision: 'current', truncated: false,
      files: [{ status: 'A', path: 'asset.bin', additions: 0, deletions: 0, binary: true, patch: '', truncated: false }],
    })
    show()
    fireEvent.click(await screen.findByText('Review changes'))
    await screen.findByText(/Review · Out of date/)
    expect((screen.getByRole('button', { name: 'Mark reviewed' }) as HTMLButtonElement).disabled).toBe(true)
  })
})
