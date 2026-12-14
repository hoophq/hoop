import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

// Every list of items is a Table or a List (COMPONENTS.md, "Tables: which
// one"), and a List's rows are List.Row: the row, its icon and its 14px text
// come from the component, not from each page. A file that renders <List>
// builds its rows with List.Row itself or in a local component it imports.
// These pages built their own rows before List.Row existed. The list only
// shrinks: move a page to List.Row (or to Table), then take it off.

const LEGACY = [
  'src/pages/Agents/index.jsx',
  'src/pages/Features/AccessControl/index.jsx',
  'src/pages/Features/AccessRequest/index.jsx',
  'src/pages/Features/AiSessionAnalyzer/RulesTab.jsx',
  'src/pages/Resources/Configure/RolesTab.jsx',
  'src/pages/Resources/index.jsx',
  'src/pages/Rulepacks/Detail/ConfigurationTab.jsx',
  'src/pages/Rulepacks/index.jsx',
]

const ROOT = join(import.meta.dirname, '..')

function files(dir) {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return files(path)
    return /\.jsx?$/.test(name) ? [path] : []
  })
}

const HAS_ROW = /<List\.Row\b/

// The local files a file imports, as paths on disk.
function localImports(file, source) {
  return [...source.matchAll(/from '(\.{1,2}\/[^']+)'/g)].flatMap(([, spec]) => {
    const base = resolve(dirname(file), spec)
    return [base, `${base}.jsx`, `${base}.js`, join(base, 'index.jsx')].filter(
      (path) => existsSync(path) && statSync(path).isFile()
    )
  })
}

function buildsOwnRows(file) {
  const source = readFileSync(file, 'utf8')
  // Our List, not Mantine's bullet list of text (List from @mantine/core).
  if (!source.includes("from '@/components/List'") || !/<List[\s>]/.test(source)) return false
  if (HAS_ROW.test(source)) return false
  return !localImports(file, source).some((path) => HAS_ROW.test(readFileSync(path, 'utf8')))
}

describe('List rows', () => {
  it('are List.Row everywhere but the legacy pages', () => {
    const offenders = [...files(join(ROOT, 'src')), ...files(join(ROOT, 'design-system'))]
      .filter((file) => !relative(ROOT, file).startsWith('src/components/'))
      .filter(buildsOwnRows)
      .map((file) => relative(ROOT, file))
      .sort()
    expect(offenders).toEqual([...LEGACY].sort())
  })
})
