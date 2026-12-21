import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { renderToStaticMarkup } from 'react-dom/server'
import { MantineProvider } from '@mantine/core'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import NewRuleButton from '@/components/NewRuleButton'
import AccessControlEmptyState from '@/pages/Features/AccessControl/sections/AccessControlEmptyState'
import AccessRequestEmptyState from '@/pages/Features/AccessRequest/sections/AccessRequestEmptyState'
import RunbooksRulesTab from '@/pages/Features/RunbooksSetup/RulesTab'
import AnalyzerEmptyState from '@/pages/Features/AiSessionAnalyzer/sections/AnalyzerEmptyState'
import DataMaskingEmptyState from '@/pages/Features/DataMasking/sections/DataMaskingEmptyState'
import GuardrailsEmptyState from '@/pages/Guardrails/sections/GuardrailsEmptyState'
import JiraEmptyState from '@/pages/JiraTemplates/sections/JiraEmptyState'
import { theme } from '@/theme'

// DES-272: a feature with no data opens on FeatureEmptyState, not a
// full-page FeaturePromotion. The empty state shows three points, its action
// and the docs button, both square and 40px (COMPONENTS.md, "Button").

const render = (node) =>
  renderToStaticMarkup(
    <MantineProvider theme={theme}>
      <MemoryRouter>{node}</MemoryRouter>
    </MantineProvider>,
  )
const buttons = (html) =>
  [...html.matchAll(/<(?:button|a)\b[^>]*class="[^"]*mantine-Button-root[^"]*"[^>]*>/g)].map((m) => m[0])
// The points are a ul of li, each with an h3 title.
const points = (html) => (html.match(/<li\b/g) || []).length
const pointTitles = (html) => (html.match(/<h3/g) || []).length

function expectEmptyState(html, { withAction = true } = {}) {
  const found = buttons(html)
  expect(found).toHaveLength(withAction ? 2 : 1)
  for (const tag of found) {
    expect(tag).toContain('data-size="md"')
    expect(tag).not.toContain('data-pill')
  }
  expect(html).toMatch(/<ul\b/)
  expect(points(html)).toBe(3)
  expect(pointTitles(html)).toBe(3)
}

const noop = () => {}

// The Runbooks rules tab reads its rules from the store and the Resource
// Roles from the API: an org with no rules, and no API call.
vi.mock('@/pages/Features/RunbooksSetup/store', () => {
  const state = { rules: [], rulesStatus: 'success' }
  return { useRunbooksSetupStore: (select) => select(state) }
})
vi.mock('@/hooks/usePaginatedConnections', () => ({
  usePaginatedConnections: () => ({ items: [], loading: false, hasMore: false, search: () => {}, loadMore: () => {} }),
}))

describe('feature empty states', () => {
  it('Approval rules: create the first rule', () => {
    const html = render(<AccessRequestEmptyState createLabel="Create Approval rule" onCreate={noop} />)
    expectEmptyState(html)
    expect(html).toContain('Create Approval rule')
  })

  it('Runbooks Setup: create the first rule', () => {
    const html = render(<RunbooksRulesTab />)
    expectEmptyState(html)
    expect(html).toContain('Create new Runbooks rule')
  })

  it('Data Masking: an action when a rule can be made, the docs alone when not', () => {
    expectEmptyState(render(<DataMaskingEmptyState agentRules sidecarRules redactProvider="" onCreate={noop} />))
    expectEmptyState(render(<DataMaskingEmptyState agentRules redactProvider="gcp" onCreate={noop} />), {
      withAction: false,
    })
  })

  it('Guardrails: an action when a rule can be made, the docs alone when not', () => {
    expectEmptyState(render(<GuardrailsEmptyState agentRules sidecarRules canCreate onCreate={noop} />))
    expectEmptyState(render(<GuardrailsEmptyState agentRules canCreate={false} onCreate={noop} />), {
      withAction: false,
    })
  })

  it('Jira Templates: configure first, then create', () => {
    const configure = render(<JiraEmptyState integrated={false} onGoConfiguration={noop} />)
    expectEmptyState(configure)
    expect(configure).toContain('Configure Jira integration')
    expectEmptyState(render(<JiraEmptyState integrated onCreate={noop} />))
  })

  it('Access Control: activate while off, create a group once on', () => {
    const off = render(<AccessControlEmptyState active={false} onActivate={noop} onCreate={noop} />)
    expectEmptyState(off)
    expect(off).toContain('Activate Access Control')
    expectEmptyState(render(<AccessControlEmptyState active onActivate={noop} onCreate={noop} />))
  })

  it('AI Analyzer: a square create menu, not the header pill', () => {
    const traffics = ['agent', 'sidecar']
    expectEmptyState(
      render(
        <AnalyzerEmptyState
          title="No AI Analyzer rules yet"
          traffics={traffics}
          action={
            <NewRuleButton pill={false} traffics={traffics} onCreate={noop}>
              Create new rule
            </NewRuleButton>
          }
        />,
      ),
    )
  })
})

const SRC = join(import.meta.dirname, '..', 'src')

function sources(dir) {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) return sources(path)
    return /\.jsx?$/.test(name) ? [path] : []
  })
}

describe('FeaturePromotion', () => {
  it('only the Upgrade Plan page shows it', () => {
    const users = sources(join(SRC, 'pages'))
      .filter((path) => /from '@\/components\/FeaturePromotion'/.test(readFileSync(path, 'utf8')))
      .map((path) => relative(SRC, path))
    expect(users).toEqual(['pages/UpgradePlan/index.jsx'])
  })
})
