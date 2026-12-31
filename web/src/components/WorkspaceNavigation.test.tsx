import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { WorkspaceNavigation } from './WorkspaceNavigation'

vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }))
vi.mock('./Sidebar', () => ({
  Sidebar: ({ onNavigate }: { onNavigate: () => void }) => (
    <aside>
      <input aria-label="filter" />
      <button onClick={onNavigate}>Task</button>
    </aside>
  ),
}))

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

function setup(matches: boolean) {
  const media = Object.assign(new EventTarget(), { matches })
  vi.stubGlobal('matchMedia', () => media)
  const onSend = vi.fn()
  render(
    <div>
      <WorkspaceNavigation />
      <main><textarea aria-label="draft" onKeyDown={onSend} defaultValue="unsent text" /></main>
    </div>,
  )
  return {
    resize(next: boolean) {
      act(() => {
        media.matches = next
        media.dispatchEvent(new Event('change'))
      })
    },
    draft: screen.getByLabelText('draft') as HTMLTextAreaElement,
    onSend,
  }
}

describe('workspace navigation', () => {
  it('opens on demand, isolates the workspace and restores focus after Escape, backdrop or selection', () => {
    setup(true)
    const opener = screen.getByRole('button', { name: 'nav.workspace' })
    const main = screen.getByRole('main')
    expect(screen.queryByRole('complementary')).toBeNull()
    for (const action of ['escape', 'backdrop', 'select', 'close']) {
      fireEvent.click(opener)
      const dialog = screen.getByRole('dialog')
      const close = within(dialog).getByRole('button', { name: 'common.close' })
      expect(document.activeElement).toBe(close)
      expect(main.inert).toBe(true)
      if (action === 'escape') fireEvent.keyDown(close, { key: 'Escape' })
      if (action === 'backdrop') fireEvent.click(dialog)
      if (action === 'select') fireEvent.click(within(dialog).getByText('Task'))
      if (action === 'close') fireEvent.click(close)
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(document.activeElement).toBe(opener)
      expect(main.inert).toBe(false)
    }
  })

  it('preserves one sidebar instance and the unsent draft across both breakpoints', () => {
    const { resize, draft, onSend } = setup(false)
    const filter = screen.getByLabelText('filter') as HTMLInputElement
    fireEvent.change(filter, { target: { value: 'project' } })
    expect(screen.queryByRole('button', { name: 'nav.workspace' })).toBeNull()
    resize(true)
    expect(screen.queryByRole('complementary')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'nav.workspace' }))
    expect(screen.getByLabelText('filter')).toBe(filter)
    resize(false)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByRole('complementary')).toBeTruthy()
    expect(filter.value).toBe('project')
    expect(draft.value).toBe('unsent text')
    expect(onSend).not.toHaveBeenCalled()
    expect(screen.getByRole('main').inert).toBe(false)
  })
})
