import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Provider } from 'react-redux'
import { store } from '../app/store'
import { i18n } from '../i18n'
import { api } from '../lib/api'
import { followingRoles, type ModelProfile } from '../lib/modelProfile'
import { ModelProfilePanel } from './ModelProfilePanel'

function profile(): ModelProfile {
  return {
    version: 1, revision: 9, mode: 'approval',
    roles: [
      { role: 'main', provider: 'a', model: 'large', status: 'active', source: 'main' },
      { role: 'summary', provider: 'a', model: 'large', status: 'active', source: 'main' },
      { role: 'review', provider: 'b', model: 'missing', status: 'missing', source: 'explicit' },
      { role: 'memory', provider: 'a', model: 'large', status: 'configured', source: 'startup' },
    ],
    tools: [{ name: 'edit', source: 'builtin', approval: 'write', exposure: 'direct' }],
    disabled: [],
  }
}
beforeEach(async () => { await i18n.changeLanguage('en') })
afterEach(() => { cleanup(); vi.restoreAllMocks() })
function panel() {
  render(<Provider store={store}><ModelProfilePanel session="one" select={vi.fn()} close={vi.fn()} /></Provider>)
}

describe('ModelProfilePanel', () => {
  it('previews inheritance by source, including independent roles using the same model', () => {
    expect(followingRoles(profile()).map(x => x.role)).toEqual(['summary'])
  })
  it('requires a separate confirmation with the revision and reloads the exclusions', async () => {
    vi.spyOn(api, 'modelProfile').mockResolvedValueOnce(profile())
      .mockResolvedValueOnce({ ...profile(), revision: 10, tools: [], disabled: ['edit'] })
    const update = vi.spyOn(api, 'restrictTool').mockResolvedValue({ status: 'ok' })
    panel()
    await screen.findByText('b/missing')
    screen.getByText(/Restore the provider/)
    fireEvent.click(screen.getByText(/^Tools ·/))
    fireEvent.click(screen.getByText('Disable'))
    expect(update).not.toHaveBeenCalled()
    fireEvent.click(screen.getByText('Save'))
    await waitFor(() => expect(update).toHaveBeenCalledWith('one', 9, 'edit', true))
    await screen.findByText('Enable')
  })
  it('disables actions when the last good catalog is stale', async () => {
    vi.spyOn(api, 'modelProfile').mockResolvedValue({ ...profile(), stale: true })
    panel()
    await screen.findByRole('alert', { hidden: true })
    fireEvent.click(screen.getByText(/^Tools ·/))
    expect((screen.getByText('Disable') as HTMLButtonElement).disabled).toBe(true)
  })
})
