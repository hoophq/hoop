import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { describe, expect, it } from 'vitest'
import { BUTTON_SIZES, BUTTON_SPACING, BUTTON_VARIANTS } from '@/components/Button/variants'
import { theme } from '@/theme'

// The button set is seven variants (plus `field`), two sizes and two shapes
// (components/Button). The wrapper throws on anything else at render time;
// this test finds it before that, in every <Button> the app and the
// design-system pages write.

const ROOT = join(import.meta.dirname, '..')
const DIRS = ['src', 'design-system']

function files(dir) {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return files(path)
    return /\.jsx?$/.test(name) ? [path] : []
  })
}

// Each <Button ...> opening tag, with braces and strings skipped.
function buttonTags(text) {
  const tags = []
  for (const match of text.matchAll(/<Button(?=[\s>/])/g)) {
    let depth = 0
    let quote = null
    for (let i = match.index + match[0].length; i < text.length; i++) {
      const ch = text[i]
      if (quote) {
        if (ch === quote) quote = null
      } else if (depth === 0 && (ch === '"' || ch === "'")) quote = ch
      else if (ch === '{') depth++
      else if (ch === '}') depth--
      else if (ch === '>' && depth === 0 && text[i - 1] !== '=') {
        tags.push({ tag: text.slice(match.index, i + 1), line: text.slice(0, match.index).split('\n').length })
        break
      }
    }
  }
  return tags
}

// The tag with everything inside {...} blanked, same length, so a prop of a
// nested element (rightSection={<Badge color="..." />}) is not read as the
// Button's own.
function topLevel(tag) {
  let depth = 0
  return [...tag]
    .map((ch) => {
      if (ch === '{') return depth++ === 0 ? ch : '_'
      if (ch === '}') return --depth === 0 ? ch : '_'
      return depth > 0 ? '_' : ch
    })
    .join('')
}

// The top-level attribute `name` of a tag: its string value, or the string
// literals in its {expression}; [] for a value with no literal or a bare prop.
// null when absent.
function attr(tag, name) {
  const at = topLevel(tag).search(new RegExp(`\\s${name}(?=[\\s=/>])`))
  if (at < 0) return null
  const m = tag
    .slice(at)
    .match(new RegExp(`^\\s${name}\\s*=\\s*(?:"([^"]*)"|'([^']*)'|\\{((?:[^{}]|\\{[^{}]*\\})*)\\})`))
  if (!m) return []
  if (m[1] !== undefined || m[2] !== undefined) return [m[1] ?? m[2]]
  return [...m[3].matchAll(/'([^']*)'|"([^"]*)"|`([^`$]*)`/g)].map((s) => s[1] ?? s[2] ?? s[3])
}

const sites = DIRS.flatMap((dir) =>
  files(join(ROOT, dir))
    .filter((file) => !file.includes(join('components', 'Button')))
    .flatMap((file) =>
      buttonTags(readFileSync(file, 'utf8')).map(({ tag, line }) => ({ where: `${relative(ROOT, file)}:${line}`, tag }))
    )
)

describe('attr', () => {
  it('reads every JSX attribute form', () => {
    expect(attr(`<Button size="xs">`, 'size')).toEqual(['xs'])
    expect(attr(`<Button size='xs'>`, 'size')).toEqual(['xs'])
    expect(attr(`<Button size = "xs">`, 'size')).toEqual(['xs'])
    expect(attr(`<Button size={big ? 'xs' : "sm"}>`, 'size')).toEqual(['xs', 'sm'])
    expect(attr('<Button size={`xs`}>', 'size')).toEqual(['xs'])
    expect(attr(`<Button color={tone}>`, 'color')).toEqual([])
    expect(attr(`<Button radius>`, 'radius')).toEqual([])
    expect(attr(`<Button leftSection={<Badge color="red" />}>`, 'color')).toBeNull()
    expect(attr(`<Button sizeX="xs">`, 'size')).toBeNull()
  })
})

describe('Button call sites', () => {
  it('finds the call sites', () => {
    expect(sites.length).toBeGreaterThan(100)
  })

  it('name a known variant', () => {
    const bad = sites.filter(({ tag }) => (attr(tag, 'variant') ?? []).some((v) => !(v in BUTTON_VARIANTS)))
    expect(bad.map((s) => s.where)).toEqual([])
  })

  it('use the default size or sm', () => {
    const bad = sites.filter(({ tag }) => (attr(tag, 'size') ?? []).some((s) => !BUTTON_SIZES.includes(s)))
    expect(bad.map((s) => s.where)).toEqual([])
  })

  it('pass no color or radius', () => {
    const bad = sites.filter(({ tag }) => attr(tag, 'color') || attr(tag, 'radius'))
    expect(bad.map((s) => s.where)).toEqual([])
  })
})

// A variant Mantine does not have (field, outline-gray) gets its colors only
// from Button.module.css: with no rule there, the button draws unstyled.
const MANTINE_VARIANTS = ['filled', 'light', 'outline', 'subtle']

describe('Button variants', () => {
  it('that are not from Mantine have a rule in Button.module.css', () => {
    const css = readFileSync(join(ROOT, 'src/components/Button/Button.module.css'), 'utf8')
    const custom = Object.values(BUTTON_VARIANTS)
      .map(({ variant }) => variant)
      .filter((variant) => !MANTINE_VARIANTS.includes(variant))
    const bad = custom.filter((variant) => {
      const rules = [...css.matchAll(new RegExp(`\\.root\\[data-variant='${variant}'\\] \\{([^}]*)\\}`, 'g'))]
      const body = rules.map((m) => m[1]).join('')
      return !['--button-bg:', '--button-hover:', '--button-color:', '--button-bd:'].every((v) => body.includes(v))
    })
    expect(custom).toContain('outline-gray')
    expect(bad).toEqual([])
  })
})

// A theme spacing value in px: rem(12) gives calc(0.75rem * var(--mantine-scale)).
function spacingPx(key) {
  const value = theme.spacing[key]
  const m = String(value).match(/^calc\(([\d.]+)rem \* var\(--mantine-scale\)\)$/)
  return m ? Number(m[1]) * 16 : NaN
}

describe('Button spacing', () => {
  it('comes from theme spacing in whole pixels', () => {
    const keys = [...BUTTON_SIZES.flatMap((size) => Object.values(BUTTON_SPACING[size])), 'xsAlt']
    const bad = keys.filter((key) => !Number.isInteger(spacingPx(key)))
    expect(bad).toEqual([])
  })
})
