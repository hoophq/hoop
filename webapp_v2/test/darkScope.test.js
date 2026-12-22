import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { DEFAULT_THEME, mergeMantineTheme } from '@mantine/core'
import { describe, expect, it } from 'vitest'
import { DARK_TOKENS, darkScopeVariables, theme } from '@/theme'

const MANTINE_CSS = join(import.meta.dirname, '..', 'node_modules', '@mantine', 'core', 'styles.layer.css')

describe('darkScopeVariables', () => {
  const vars = darkScopeVariables(mergeMantineTheme(DEFAULT_THEME, theme))

  it('takes the dark tokens', () => {
    for (const [name, { value }] of Object.entries(DARK_TOKENS)) expect(vars[name]).toBe(value)
  })

  it('re-declares the root variables that read the scheme', () => {
    expect(vars['--mantine-color-scheme']).toBe('dark')
    expect(vars['--mantine-primary-color-light']).toBe('var(--mantine-color-indigo-light)')
    expect(vars['--mantine-color-indigo-light']).toMatch(/^rgba/)
  })
})

// Inside a DarkScope a component matches Mantine's light rule (from <html>) and
// its dark rule (from the scope) with the same specificity: the later one wins.
describe('Mantine component rules', () => {
  it('put each dark rule after its light rule, except Pill', () => {
    const css = readFileSync(MANTINE_CSS, 'utf8')
    const first = { light: new Map(), dark: new Map() }
    const RULE = /(?::where\()?\[data-mantine-color-scheme='(light|dark)'\]\)?\s*(\.[^{,]+)\{/g
    for (const match of css.matchAll(RULE)) {
      const seen = first[match[1]]
      const key = match[2].trim()
      if (!seen.has(key)) seen.set(key, match.index)
    }
    const darkFirst = [...first.dark].filter(([key, at]) => first.light.has(key) && at < first.light.get(key))
    expect(first.dark.size).toBeGreaterThan(50)
    expect(darkFirst.map(([key]) => key)).toEqual(['.m_7cda1cd6'])
  })
})
