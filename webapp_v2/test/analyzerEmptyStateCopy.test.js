import { describe, expect, it } from 'vitest'
import { contextHint, levelActionsHint, needsProviderFirst, ruleHint } from '@/pages/Features/AiSessionAnalyzer/helpers'
import { TRAFFIC_AGENT, TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'

describe('ruleHint', () => {
  it('names what each traffic reaches', () => {
    expect(ruleHint([TRAFFIC_SIDECAR])).toMatch(/on your sidecar listeners\.$/)
    expect(ruleHint([TRAFFIC_AGENT])).toMatch(/on your Resource Roles\.$/)
    expect(ruleHint([TRAFFIC_AGENT, TRAFFIC_SIDECAR])).toMatch(/on your sidecar listeners and Resource Roles\.$/)
  })

  it('names no target before the traffics are known', () => {
    expect(ruleHint([])).toBe('A rule tells AI Analyzer what to do with risky commands.')
  })
})

describe('needsProviderFirst', () => {
  it('is true only when every creatable rule is an agent rule', () => {
    expect(needsProviderFirst([TRAFFIC_AGENT])).toBe(true)
    expect(needsProviderFirst([TRAFFIC_SIDECAR])).toBe(false)
    expect(needsProviderFirst([TRAFFIC_AGENT, TRAFFIC_SIDECAR])).toBe(false)
    expect(needsProviderFirst([])).toBe(false)
  })
})

describe('contextHint', () => {
  it('claims schema and index context only for agent rules', () => {
    expect(contextHint([TRAFFIC_AGENT])).toMatch(/schema, indexes/)
    expect(contextHint([TRAFFIC_SIDECAR])).not.toMatch(/schema|indexes/)
    expect(contextHint([TRAFFIC_AGENT, TRAFFIC_SIDECAR])).not.toMatch(/schema|indexes/)
  })
})

describe('levelActionsHint', () => {
  it('lists Warn and Hold for approval for sidecar rules only', () => {
    expect(levelActionsHint([TRAFFIC_SIDECAR])).toContain('allow, warn, hold for approval or block')
    expect(levelActionsHint([TRAFFIC_AGENT])).toContain('allow, block or require an access request')
    expect(levelActionsHint([TRAFFIC_AGENT])).not.toMatch(/warn/)
  })

  it('names no action when both traffics apply', () => {
    expect(levelActionsHint([TRAFFIC_AGENT, TRAFFIC_SIDECAR])).toBe(
      'Set the action for each risk level, from allowing a command to blocking it.',
    )
  })
})
