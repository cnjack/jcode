/**
 * TerminalPanel — bottom-docked terminal using xterm.js.
 *
 * Attach to an existing terminal for this task or create one as its
 * controller. Reconnect from the last rendered byte, without replaying input.
 */

import { useEffect, useRef, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'
import { XMarkIcon } from '@heroicons/react/24/outline'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { sessionControls as controls } from '../lib/sessionControl'
import { api } from '../lib/api'
import { wsBase } from '../lib/apiBase'
import { getAuthToken } from '../lib/authToken'
import '@xterm/xterm/css/xterm.css'

interface Props {
  task: string
  onClose: () => void
}

export function TerminalPanel({ task, onClose }: Props) {
  const { t } = useTranslation()
  const termElRef = useRef<HTMLDivElement | null>(null)
  useSyncExternalStore(controls.subscribe, controls.version)
  const writable = controls.canWrite(task)
  const currentID = useRef('')

  useEffect(() => {
    const termEl = termElRef.current
    if (!termEl) return
    // Capture the narrowed, non-null element so the nested function declarations
    // below (which TS re-widens termEl back to HTMLDivElement | null inside)
    // keep a definitive HTMLElement reference for xterm.open + the observers.
    const el = termEl

    let term: Terminal | null = null
    let fitAddon: FitAddon | null = null
    let ws: WebSocket | null = null
    let resizeObserver: ResizeObserver | null = null
    let themeObserver: MutationObserver | null = null

    // Read a CSS custom property from :root and strip whitespace. Falls back to
    // the provided default when the token is unset (e.g. before tokens load).
    function readToken(name: string, fallback: string): string {
      const v = getComputedStyle(document.documentElement).getPropertyValue(name).trim()
      return v || fallback
    }

    // Build an xterm theme object from the --term-* tokens. xterm needs resolved
    // color strings (it can't read var(...)), so we resolve them at call time —
    // both on init and whenever the theme observer fires (light/dark switch).
    function termTheme() {
      return {
        background: readToken('--term-bg', '#18181b'),
        foreground: readToken('--term-fg', '#e4e4e7'),
        cursor: readToken('--term-cursor', '#FF8400'),
        selectionBackground: readToken('--term-selection', '#3f3f4680'),
        black: readToken('--term-black', '#09090b'),
        red: readToken('--term-red', '#ef4444'),
        green: readToken('--term-green', '#22c55e'),
        yellow: readToken('--term-yellow', '#eab308'),
        blue: readToken('--term-blue', '#3b82f6'),
        magenta: readToken('--term-magenta', '#a855f7'),
        cyan: readToken('--term-cyan', '#06b6d4'),
        white: readToken('--term-white', '#d4d4d8'),
        brightBlack: readToken('--term-bright-black', '#71717a'),
        brightRed: readToken('--term-bright-red', '#f87171'),
        brightGreen: readToken('--term-bright-green', '#4ade80'),
        brightYellow: readToken('--term-bright-yellow', '#facc15'),
        brightBlue: readToken('--term-bright-blue', '#60a5fa'),
        brightMagenta: readToken('--term-bright-magenta', '#c084fc'),
        brightCyan: readToken('--term-bright-cyan', '#22d3ee'),
        brightWhite: readToken('--term-bright-white', '#fafafa'),
      }
    }

    let offset = 0
    let reconnects = 0
    let timer: ReturnType<typeof setTimeout> | undefined
    function sendResize() {
      if (ws?.readyState === WebSocket.OPEN && term && controls.canWrite(task)) {
        ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
      }
    }

    function connectWS(ptyId: string) {
      if (!term) return
      const url = wsBase() + '/api/pty/' + encodeURIComponent(ptyId) + '/ws?offset=' + offset
      const token = getAuthToken()
      const socket = token ? new WebSocket(url, ['jcode-auth', token]) : new WebSocket(url)
      ws = socket
      socket.binaryType = 'arraybuffer'
      socket.onopen = () => {
        const binding = controls.terminal(task)
        if (binding) {
          socket.send(JSON.stringify(binding))
          sendResize()
        }
      }
      socket.onclose = event => {
        if (!term || socket !== ws) return
        if (event.code === 4003) controls.invalidate(task)
        if (event.code === 1000 || reconnects >= 5) {
          term.writeln('\r\n' + t('terminal.sessionEnded'))
          return
        }
        if (!reconnects) term.writeln('\r\n' + t('handoff.reconnecting'))
        timer = setTimeout(() => connectWS(ptyId), Math.min(500 * (2 ** reconnects++), 8000))
      }
      socket.onmessage = event => {
        if (!term || socket !== ws) return
        if (event.data instanceof ArrayBuffer) {
          reconnects = 0
          offset += event.data.byteLength
          term.write(new Uint8Array(event.data))
          return
        }
        const frame = JSON.parse(event.data as string)
        if (frame.type === 'cursor' && Number.isSafeInteger(frame.offset)) {
          offset = frame.offset
          if (frame.gap) term.writeln('\r\n' + t('handoff.terminalGap', { offset }))
        }
      }
    }
    let waitingForShell = false
    async function discover() {
      try {
        const existing = await api.ptyList(task)
        if (!term) return
        if (!existing.sessions.length && !writable) {
          if (!waitingForShell) term.writeln(t('handoff.noShell'))
          waitingForShell = true
          timer = setTimeout(discover, 2500)
          return
        }
        const id = existing.sessions[0] || (await api.ptyCreate(task)).id
        if (!term) return
        currentID.current = id
        term.onData(data => {
          if (ws?.readyState === WebSocket.OPEN && controls.canWrite(task)) {
            ws.send(new TextEncoder().encode(data))
          }
        })
        connectWS(id)
      } catch (err: unknown) {
        if (!term) return
        if (!writable) {
          timer = setTimeout(discover, 5000)
          return
        }
        const msg = err instanceof Error ? err.message : String(err)
        term.writeln(t('terminal.failedCreate', { msg }))
      }
    }
    async function init() {
      term = new Terminal({
        cursorBlink: true,
        fontSize: 13,
        fontFamily: "'JetBrains Mono', 'Fira Code', 'Cascadia Code', Menlo, Monaco, monospace",
        theme: termTheme(),
      })

      fitAddon = new FitAddon()
      term.loadAddon(fitAddon)
      term.loadAddon(new WebLinksAddon())
      term.open(el)
      fitAddon.fit()

      resizeObserver = new ResizeObserver(() => {
        fitAddon?.fit()
        sendResize()
      })
      resizeObserver.observe(el)

      themeObserver = new MutationObserver(() => {
        if (term) term.options.theme = termTheme()
      })
      themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })

      await discover()
    }

    void init()
    // A focus change detaches only this viewer. Explicit close by the
    // controller or engine teardown ends the shared backend.
    return () => {
      resizeObserver?.disconnect()
      resizeObserver = null
      themeObserver?.disconnect()
      themeObserver = null
      if (ws) {
        ws.onmessage = null
        ws.onclose = null
        ws.onerror = null
        ws.onopen = null
        ws.close()
        ws = null
      }
      clearTimeout(timer)
      currentID.current = ''
      if (term) {
        term.dispose()
        term = null
      }
      fitAddon = null
    }
  }, [task, writable, t])

  return (
    <div className="flex h-full flex-col" style={{ background: 'var(--color-background)' }}>
      {/* Tab bar — a single terminal plus the close-panel control on the right. */}
      <div
        className="flex h-8 shrink-0 items-center gap-1 px-2"
        style={{ borderBottom: '1px solid var(--color-border)', background: 'var(--color-background)' }}
      >
        <div className="flex h-full min-w-0 flex-1 items-center gap-0.5 overflow-x-auto">
          <div
            role="button"
            tabIndex={0}
            aria-pressed="true"
            aria-label={t('terminal.shell', { n: 1 })}
            className="inline-flex h-[22px] shrink-0 items-center gap-1 rounded-[var(--radius-sm)] px-2 font-mono text-[11px] font-medium text-[var(--color-foreground)] transition-[background,color] duration-100"
            style={{
              fontFamily: 'var(--font-mono)',
              background: 'color-mix(in srgb, var(--color-foreground) 10%, transparent)',
            }}
          >
            <span className="pointer-events-none">{t('terminal.shell', { n: 1 })}</span>
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-0.5">
          <button
            type="button"
            onClick={() => {
              if (currentID.current && controls.canWrite(task)) void api.ptyKill(currentID.current, task).catch(() => controls.invalidate(task))
              onClose()
            }}
            title={t('terminal.closePanel')}
            className="flex h-5 w-5 items-center justify-center rounded-[var(--radius-sm)] text-[var(--color-muted-foreground)] transition-[background,color] duration-100 hover:bg-[color-mix(in_srgb,var(--color-foreground)_8%,transparent)] hover:text-[var(--color-foreground)]"
          >
            <XMarkIcon className="h-3 w-3" />
          </button>
        </div>
      </div>

      {/* Terminal area. Padding + term-bg live on .xterm via styles.css
          (mirrors Vue TerminalInstance :deep(.xterm) rules). */}
      <div
        ref={termElRef}
        className="relative min-h-0 flex-1"
        style={{ background: 'var(--term-bg, var(--color-background))' }}
      />
    </div>
  )
}
