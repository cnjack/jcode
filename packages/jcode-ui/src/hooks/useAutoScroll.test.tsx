import { renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { useAutoScroll } from 'jcode-ui-core/hooks'
import type { MutableRefObject } from 'react'

afterEach(() => {
  vi.restoreAllMocks()
})

// The Thread container uses the browser's default scroll-behavior so an
// assignment snaps immediately. Explicit smooth requests still animate.
describe('useAutoScroll.scrollToBottom', () => {
  function attachScrollContainer() {
    const el = document.createElement('div')
    let scrollTop = 0
    Object.defineProperty(el, 'scrollHeight', {
      configurable: true,
      get: () => 1000,
    })
    Object.defineProperty(el, 'scrollTop', {
      configurable: true,
      get: () => scrollTop,
      set: (v: number) => {
        scrollTop = v
      },
    })
    const scrollTo = vi.fn()
    Object.defineProperty(el, 'scrollTo', {
      configurable: true,
      value: scrollTo,
    })
    return { el, scrollTo, getScrollTop: () => scrollTop }
  }

  it('snaps via scrollTop assignment for the default behavior', () => {
    const { el, scrollTo, getScrollTop } = attachScrollContainer()
    const { result } = renderHook(() => useAutoScroll<HTMLDivElement>())
    ;(result.current.ref as MutableRefObject<HTMLDivElement | null>).current = el

    result.current.scrollToBottom()

    expect(getScrollTop()).toBe(1000)
    expect(scrollTo).not.toHaveBeenCalled()
    expect(result.current.getIsAtBottom()).toBe(true)
  })

  it('animates only for an explicit smooth request', () => {
    const { el, scrollTo } = attachScrollContainer()
    const { result } = renderHook(() => useAutoScroll<HTMLDivElement>())
    ;(result.current.ref as MutableRefObject<HTMLDivElement | null>).current = el

    result.current.scrollToBottom('smooth')

    expect(scrollTo).toHaveBeenCalledWith({ top: 1000, behavior: 'smooth' })
  })
})
