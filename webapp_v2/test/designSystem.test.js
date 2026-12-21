import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import viteConfig from '../vite.config.js'

// The design-system pages (design-system/, `npm run design`) are for the dev
// server only. `vite build` builds the entries in build.rollupOptions.input,
// or index.html when there is none, so they stay out of dist/ while nothing
// adds them there or imports them from the app.

const ROOT = join(import.meta.dirname, '..')

function files(dir) {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return files(path)
    return /\.(jsx?|css)$/.test(name) ? [path] : []
  })
}

describe('design-system pages', () => {
  it('are not a build entry', () => {
    const config = viteConfig({ command: 'build', mode: 'production' })
    const input = config.build?.rollupOptions?.input
    const entries = input === undefined ? [] : [input].flat().flatMap((i) => (typeof i === 'object' ? Object.values(i) : [i]))
    expect(entries.filter((entry) => String(entry).includes('design-system'))).toEqual([])
  })

  it('are not imported by the app', () => {
    const IMPORT = /(?:from\s+|import\s*\(\s*|import\s+)['"][^'"]*design-system/
    const importers = files(join(ROOT, 'src')).filter((file) => IMPORT.test(readFileSync(file, 'utf8')))
    expect(importers).toEqual([])
  })
})
