import { useId, useLayoutEffect, useRef, useState } from 'react'
import { Bars3Icon, XMarkIcon } from '@heroicons/react/24/outline'
import { useTranslation } from 'react-i18next'
import { Sidebar } from './Sidebar'

// Matches the right panel. Keep the same Sidebar mounted across resizes so
// filters, expanded projects and selection don't need a second state store.
const compactWidth = '(max-width: 899px)'

const widthKey = 'jcode.sidebarWidth'
const defaultWidth = 320
const minWidth = 220
const maxWidth = () => Math.max(minWidth, Math.min(480, Math.floor(window.innerWidth * 0.42)))

function initialWidth() {
  try {
    const saved = Number(localStorage.getItem(widthKey))
    if (Number.isFinite(saved) && saved >= minWidth && saved <= 480) return saved
  } catch { /* storage unavailable */ }
  return defaultWidth
}

function SidebarResize({ controls }: { controls: string }) {
  const { t } = useTranslation()
  const handle = useRef<HTMLDivElement>(null)
  const drag = useRef<{ id: number; x: number; start: number } | null>(null)
  const [preferred, setPreferred] = useState(initialWidth)
  const [limit, setLimit] = useState(maxWidth)
  const width = Math.min(preferred, limit)
  useLayoutEffect(() => {
    const update = () => setLimit(maxWidth())
    window.addEventListener('resize', update)
    return () => window.removeEventListener('resize', update)
  }, [])
  useLayoutEffect(() => {
    // The sidebar and native title bar read the same width from their shell.
    const shell = handle.current?.parentElement
    shell?.style.setProperty('--sidebar-width', width + 'px')
    return () => { shell?.style.removeProperty('--sidebar-width') }
  }, [width])

  function resize(next: number, save = true) {
    const value = Math.max(minWidth, Math.min(limit, Math.round(next)))
    setPreferred(value)
    if (save) {
      try { localStorage.setItem(widthKey, String(value)) } catch { /* session only */ }
    }
  }
  return (
    <div
      ref={handle}
      className="workspace-nav-resize"
      role="separator"
      aria-controls={controls}
      aria-orientation="vertical"
      aria-label={t('workspace.resizeSidebar')}
      aria-valuemin={minWidth}
      aria-valuemax={limit}
      aria-valuenow={width}
      tabIndex={0}
      onDoubleClick={() => resize(defaultWidth)}
      onKeyDown={(event) => {
        switch (event.key) {
          case 'ArrowLeft': resize(width - 16); break
          case 'ArrowRight': resize(width + 16); break
          case 'Home': resize(minWidth); break
          case 'End': resize(limit); break
          default: return
        }
        event.preventDefault()
      }}
      onPointerDown={(event) => {
        if (event.button !== 0 || drag.current) return
        event.preventDefault()
        event.currentTarget.setPointerCapture(event.pointerId)
        drag.current = { id: event.pointerId, x: event.clientX, start: width }
      }}
      onPointerMove={(event) => {
        const start = drag.current
        if (start && start.id === event.pointerId) resize(start.start + event.clientX - start.x, false)
      }}
      onPointerUp={(event) => {
        const start = drag.current
        if (!start || start.id !== event.pointerId) return
        drag.current = null
        resize(start.start + event.clientX - start.x)
      }}
      onLostPointerCapture={() => {
        if (drag.current) setPreferred(drag.current.start)
        drag.current = null
      }}
    />
  )
}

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
      {!compact && <SidebarResize controls={id} />}
    </>
  )
}
