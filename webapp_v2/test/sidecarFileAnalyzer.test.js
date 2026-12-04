import { describe, expect, it } from 'vitest'
import { analyzesFromFile } from '@/pages/Sidecars/config'

const fromFile = (reported) => ({
  configuration: { load_from_disk: true },
  reported_configuration: reported,
})

describe('analyzesFromFile', () => {
  it('is false for a provider with no listener that analyzes', () => {
    expect(analyzesFromFile(fromFile({ analyzer: { provider: 'openai' }, listeners: [{ name: 'pg' }] }))).toBe(false)
  })

  it('is true for a listener with an analyzer block', () => {
    expect(analyzesFromFile(fromFile({ listeners: [{ name: 'pg', analyzer: { trigger: {} } }] }))).toBe(true)
  })

  it('is true for a top-level ai_analysis rule the listener inherits', () => {
    const reported = { guardrails: { rules: [{ type: 'ai_analysis' }] }, listeners: [{ name: 'pg' }] }
    expect(analyzesFromFile(fromFile(reported))).toBe(true)
  })

  it('is false when the listener drops the top-level rules with an empty list', () => {
    const reported = {
      guardrails: { rules: [{ type: 'ai_analysis' }] },
      listeners: [{ name: 'pg', guardrails: { rules: [] } }],
    }
    expect(analyzesFromFile(fromFile(reported))).toBe(false)
  })

  it('is false for a sidecar that Hoop configures', () => {
    expect(analyzesFromFile({ configuration: {}, reported_configuration: { listeners: [{ analyzer: {} }] } })).toBe(false)
  })
})
