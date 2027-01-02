import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { createMockRuntime, RuntimeProvider } from 'jcode-ui-core/runtime'
import { Provider } from 'react-redux'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { outbox } from '../app/outbox'
import { chatActions, conversationLoadActions, sessionActions, store } from '../app/store'
import { useChatRuntime } from '../app/runtime'
import { i18n } from '../i18n'
import { sessionControls as controls, type SessionControl } from '../lib/sessionControl'
import { ChatView } from './ChatView'

const task = 'idle-scratch'
const grant = (state: SessionControl['state']): SessionControl => ({
  session_id: task, state, owner: 'window', epoch: 'current', expires_at: Date.now() + 90000,
})

beforeEach(async () => {
  await i18n.changeLanguage('en')
  store.dispatch(sessionActions.setCurrentSession(task))
  store.dispatch(sessionActions.setWorkspaceKind('scratch'))
})

afterEach(() => {
  cleanup()
  store.dispatch(conversationLoadActions.reset())
  store.dispatch(chatActions.clearChat())
  controls.configure(false)
  vi.restoreAllMocks()
})

function renderChat() {
  return render(
    <Provider store={store}>
      <RuntimeProvider runtime={createMockRuntime()}><ChatView /></RuntimeProvider>
    </Provider>,
  )
}

describe('empty scratch session control', () => {
  it('keeps the editor through a failed control check and restores it without submitting', async () => {
    const send = vi.fn(async () => grant('controller'))
    const enqueue = vi.spyOn(outbox, 'enqueue').mockResolvedValue(true)
    controls.configure(true, send)
    await controls.refresh(task)
    renderChat()
    const input = screen.getByRole('textbox') as HTMLTextAreaElement
    fireEvent.change(input, { target: { value: 'keep me' } })
    send.mockRejectedValueOnce(new Error('offline'))
    await act(async () => { await controls.refresh(task) })
    expect(screen.getByText(i18n.t('handoff.drafting'))).toBeTruthy()
    expect(screen.getByRole('textbox')).toBe(input)
    expect(input.value).toBe('keep me')
    fireEvent.change(input, { target: { value: 'edited while offline' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await act(async () => { fireEvent.click(screen.getByRole('button', { name: i18n.t('handoff.join') })) })
    expect(screen.queryByText(i18n.t('handoff.drafting'))).toBeNull()
    expect(input.value).toBe('edited while offline')
    expect(enqueue).not.toHaveBeenCalled()
    expect((screen.getByRole('button', { name: i18n.t('chat.send') }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('explains an empty read-only conversation without giving an observer a composer', async () => {
    controls.configure(true, async () => grant('observer'))
    await controls.refresh(task)
    renderChat()
    expect(screen.getByRole('heading', { name: i18n.t('handoff.readOnly') })).toBeTruthy()
    expect(screen.queryByRole('textbox')).toBeNull()
  })
})

function ConnectedChat() {
  const runtime = useChatRuntime()
  return <RuntimeProvider runtime={runtime}><ChatView /></RuntimeProvider>
}

it('retains the panel, scroller and editor during a same-layout conversation switch', async () => {
  controls.configure(true, async id => ({ ...grant('controller'), session_id: id }))
  await controls.refresh(task)
  await controls.refresh('next')
  store.dispatch(chatActions.addMessage({ role: 'user', content: 'first message' }))
  const { container } = render(<Provider store={store}><ConnectedChat /></Provider>)
  const panel = container.querySelector('.chat-panel')
  const scroller = container.querySelector('.jcode-thread')
  const editor = screen.getByRole('textbox') as HTMLTextAreaElement
  const unchanged = () => {
    expect(container.querySelector('.chat-panel')).toBe(panel)
    expect(container.querySelector('.jcode-thread')).toBe(scroller)
    expect(screen.getByRole('textbox')).toBe(editor)
    expect(container.querySelector('.conversation-loading,.resume-skeleton')).toBeNull()
  }
  expect(scroller).toBeTruthy()
  expect(scroller?.classList.contains('scroll-smooth')).toBe(false)
  fireEvent.change(editor, { target: { value: 'previous draft' } })
  act(() => {
    store.dispatch(conversationLoadActions.begin({
      requestId: 'req', target: { uuid: 'next', project: '/workspace' }, keepForeground: true,
    }))
  })
  unchanged()
  expect(editor.value).toBe('previous draft')
  act(() => {
    store.dispatch(chatActions.replaceConversation([{
      kind: 'message', seq: 123, data: { id: 'new', content: 'second message', role: 'user', timestamp: 1 },
    }]))
    store.dispatch(sessionActions.setCurrentSession('next'))
    store.dispatch(conversationLoadActions.finish({ requestId: 'req' }))
  })
  unchanged()
  expect(editor.value).toBe('')
})
