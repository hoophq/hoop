import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { theme, cssVariablesResolver, DARK_TOKENS, HOOP_TOKENS, LIGHT_TOKENS, TOKEN_GROUPS } from '@/theme'

// theme.js is the one source of the visual system, and the design-system pages
// (`npm run design`) render from it.

const SRC = join(import.meta.dirname, '..', 'src')

function files(dir) {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return files(path)
    return /\.(jsx?|css)$/.test(name) ? [path] : []
  })
}

describe('cssVariablesResolver', () => {
  // A change here changes every page. Update the snapshot (`npx vitest run -u`)
  // only when the change is intended.
  it('emits the same CSS variables', () => {
    expect(cssVariablesResolver(theme)).toMatchSnapshot()
  })
})

describe('role tokens', () => {
  it.each([...Object.entries({ ...HOOP_TOKENS, ...LIGHT_TOKENS }), ...Object.entries(DARK_TOKENS)])('%s has a known group and a note', (_, token) => {
    expect(Object.keys(TOKEN_GROUPS)).toContain(token.group)
    expect(token.note.trim()).not.toBe('')
  })
})

describe('palettes', () => {
  // A palette the app names but the theme does not define resolves to
  // Mantine's default, outside theme.js.
  it('every palette the app names is in theme.colors', () => {
    const PALETTES = 'gray|dark|red|pink|grape|violet|indigo|blue|cyan|teal|green|lime|yellow|orange|amber|sky|slate'
    const USE = new RegExp(`\\b(?:color|c|bg)=["'](${PALETTES})(?:\\.\\d)?["']|--mantine-color-(${PALETTES})-`, 'g')
    const used = new Set()
    for (const file of files(SRC)) {
      for (const match of readFileSync(file, 'utf8').matchAll(USE)) used.add(match[1] || match[2])
    }
    const missing = [...used].filter((name) => !theme.colors[name])
    expect(missing).toEqual([])
  })
})
