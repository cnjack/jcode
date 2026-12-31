import { useId, useLayoutEffect, useRef, useState } from 'react'
import { Bars3Icon, XMarkIcon } from '@heroicons/react/24/outline'
import { useTranslation } from 'react-i18next'
import { Sidebar } from './Sidebar'

// Matches the right panel. Keep the same Sidebar mounted across resizes so
// filters, expanded projects and selection don't need a second state store.
const compactWidth = '(max-width: 899px)'

export function WorkspaceNavigation() {
  const { t } = useTranslation()
  const id = useId()
  const [compact, setCompact] = useState(() => window.matchMedia?.(compactWidth).matches ?? false)
  const [open, setOpen] = useState(false)
  const trigger = useRef<HTMLButtonElement>(null)
  const layer = useRef<HTMLDivElement>(null)
  const closeButton = useRef<HTMLButtonElement>(null)
  const modal = compact && open

  useLayoutEffect(() => {
    const media = window.matchMedia?.(compactWidth)
    if (!media) return
    const update = () => {
      setCompact(media.matches)
      setOpen(false)
      if (media.matches && layer.current?.contains(document.activeElement)) {
        requestAnimationFrame(() => trigger.current?.focus())
      }
    }
    media.addEventListener('change', update)
    return () => media.removeEventListener('change', update)
  }, [])

  useLayoutEffect(() => {
    if (!modal) return
    const root = layer.current
    const opener = trigger.current
    if (!root?.parentElement) return
    // Nested menus/confirmations are portaled to the document body. Inert
    // only the rest of the app shell, keeping these controls reachable.
    const siblings = [...root.parentElement.children].filter((node): node is HTMLElement =>
      node instanceof HTMLElement && node !== root && !node.inert)
    siblings.forEach((node) => { node.inert = true })
    closeButton.current?.focus()
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented) {
        event.preventDefault()
        setOpen(false)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('keydown', onKey)
      siblings.forEach((node) => { node.inert = false })
      if (opener?.isConnected && !opener.hidden) opener.focus()
    }
  }, [modal])

  return (
    <>
      <button
        ref={trigger}
        type="button"
        hidden={!compact}
        className="workspace-nav-trigger"
        aria-expanded={modal}
        aria-controls={id}
        aria-label={t('nav.workspace')}
        onClick={() => setOpen(true)}
      >
        <Bars3Icon className="h-5 w-5" />
        <span>{t('nav.workspace')}</span>
      </button>
      <div
        id={id}
        ref={layer}
        hidden={compact && !modal}
        className="workspace-nav"
        role={modal ? 'dialog' : undefined}
        aria-modal={modal || undefined}
        aria-label={modal ? t('nav.workspace') : undefined}
        onClick={(event) => { if (modal && event.target === event.currentTarget) setOpen(false) }}
      >
        <div className="workspace-nav-panel">
          {modal && (
            <div className="flex shrink-0 items-center justify-between pl-5 pr-2 pt-1">
              <span className="text-sm font-semibold">{t('nav.workspace')}</span>
              <button
                ref={closeButton}
                type="button"
                aria-label={t('common.close')}
                className="grid h-11 w-11 place-items-center rounded-[var(--radius-lg)] hover:bg-[var(--color-muted)]"
                onClick={() => setOpen(false)}
              >
                <XMarkIcon className="h-5 w-5" />
              </button>
            </div>
          )}
          <Sidebar onNavigate={() => setOpen(false)} />
        </div>
      </div>
    </>
  )
}
