import { describe, expect, it, vi } from 'vitest'

vi.mock('@/services/sidecars', () => ({ sidecarsService: {} }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: () => () => {} } }))

const { fileAnalyzerListeners } = await import('@/pages/Sidecars/config')
const { fileRuleSummary, fileRulesFor } = await import('@/pages/Features/AiSessionAnalyzer/useFileAnalyzerRules')

const fromFile = (reported) => ({
  id: 's1',
  name: 'data-sidecar',
  configuration: { load_from_disk: true },
  reported_configuration: reported,
})
const names = (sidecar) => fileAnalyzerListeners(sidecar).map((e) => e.listener.name)

describe('fileAnalyzerListeners', () => {
  it('skips a provider with no listener that analyzes', () => {
    expect(names(fromFile({ analyzer: { provider: 'openai' }, listeners: [{ name: 'pg' }] }))).toEqual([])
  })

  it('lists a listener with an analyzer block', () => {
    expect(names(fromFile({ listeners: [{ name: 'pg', analyzer: { high: 'block' } }, { name: 'api' }] }))).toEqual(['pg'])
  })

  it('lists a listener that inherits a top-level ai_analysis rule', () => {
    const reported = { guardrails: { rules: [{ type: 'ai_analysis' }] }, listeners: [{ name: 'pg' }] }
    expect(names(fromFile(reported))).toEqual(['pg'])
  })

  it('skips a listener that drops the top-level rules with an empty list', () => {
    const reported = {
      guardrails: { rules: [{ type: 'ai_analysis' }] },
      listeners: [{ name: 'pg', guardrails: { rules: [] } }],
    }
    expect(names(fromFile(reported))).toEqual([])
  })

  it('skips a sidecar that Hoop configures', () => {
    expect(names({ configuration: {}, reported_configuration: { listeners: [{ name: 'pg', analyzer: {} }] } })).toEqual([])
  })
})

describe('fileRuleSummary', () => {
  it('names the action of each set level', () => {
    expect(fileRuleSummary({ block: { high: 'require_review', medium: 'warn' }, deprecated: [] })).toBe(
      'High: Hold for approval · Medium: Warn',
    )
  })

  it('names the deprecated guardrail rules', () => {
    expect(fileRuleSummary({ block: null, deprecated: [{ rule: { name: 'risky' } }] })).toBe('Guardrail rule risky')
  })

  it('names both forms on a lane that is migrating', () => {
    expect(fileRuleSummary({ block: { high: 'block' }, deprecated: [{ rule: { name: 'risky' } }] })).toBe(
      'High: Block · Guardrail rule risky',
    )
  })
})

describe('fileRulesFor', () => {
  const rules = [
    { sidecarId: 's1', listenerName: 'pg' },
    { sidecarId: 's1', listenerName: 'api' },
    { sidecarId: 's2', listenerName: 'pg' },
  ]

  it('keeps every row with no selection', () => {
    expect(fileRulesFor(rules, null)).toHaveLength(3)
  })

  it('keeps the rows of a selected sidecar', () => {
    expect(fileRulesFor(rules, { sidecarId: 's1', listenerName: '' })).toHaveLength(2)
  })

  it('keeps the row of a selected listener', () => {
    expect(fileRulesFor(rules, { sidecarId: 's1', listenerName: 'api' })).toEqual([rules[1]])
  })
})
