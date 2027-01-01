// @vitest-environment node
import { build } from 'vite'
import { expect, it } from 'vitest'

// jsdom cannot exercise media queries or Tailwind's cascade layers. Check the
// CSS emitted by the same Vite configuration that the desktop shell embeds.
it('keeps desktop settings beside the rail with a single macOS title bar inset', async () => {
  const result = await build({
    logLevel: 'error',
    build: { write: false, rollupOptions: { input: 'src/styles.css' } },
  })
  const files = [result].flat().flatMap((output) => 'output' in output ? output.output : [])
  const asset = files.find((file) => file.type === 'asset' && file.fileName.endsWith('.css'))
  const css = asset?.type === 'asset' ? String(asset.source) : ''
  // Both utilities share a layer and specificity. A late package flex-col
  // otherwise overrides the host's desktop direction at every width.
  const column = css.lastIndexOf('.flex-col{')
  expect(column).toBeGreaterThanOrEqual(0)
  expect(css.lastIndexOf('.sm\\:flex-row{')).toBeGreaterThan(column)
  expect(css).not.toMatch(/\.is-tauri-macos \.settings-shell[^{]*\{[^}]*padding-top:/)
})
