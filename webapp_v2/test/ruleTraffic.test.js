import { describe, expect, it } from 'vitest'
import {
  RULE_KIND_ANALYZER,
  RULE_KIND_GUARDRAIL,
  TRAFFIC_AGENT,
  TRAFFIC_BOTH,
  TRAFFIC_SIDECAR,
  ruleTraffic,
} from '@/utils/ruleTraffic'

// What the sidecar analyzer form saves: agent fields at their defaults.
const sidecarAnalyzer = (extra = {}) => ({
  connection_names: [],
  risk_evaluation: {
    low_risk_action: 'allow_execution',
    medium_risk_action: 'allow_execution',
    high_risk_action: 'allow_execution',
  },
  agentic: false,
  sidecar_spec: { low: 'allow' },
  ...extra,
})

describe('ruleTraffic', () => {
  it('a sidecar analyzer rule with no listener yet is sidecar traffic', () => {
    expect(ruleTraffic(RULE_KIND_ANALYZER, sidecarAnalyzer({ sidecar_targets: null }))).toBe(TRAFFIC_SIDECAR)
    expect(ruleTraffic(RULE_KIND_ANALYZER, sidecarAnalyzer({ sidecar_targets: [] }))).toBe(TRAFFIC_SIDECAR)
  })

  it('an unbound analyzer rule with agent fields stays agent traffic', () => {
    expect(ruleTraffic(RULE_KIND_ANALYZER, sidecarAnalyzer({ agentic: true }))).toBe(TRAFFIC_AGENT)
    expect(ruleTraffic(RULE_KIND_ANALYZER, { connection_names: [], sidecar_spec: null })).toBe(TRAFFIC_AGENT)
  })

  it('bindings decide when there are any', () => {
    const targets = [{ sidecar_id: 's1' }]
    expect(ruleTraffic(RULE_KIND_ANALYZER, sidecarAnalyzer({ sidecar_targets: targets }))).toBe(TRAFFIC_SIDECAR)
    expect(ruleTraffic(RULE_KIND_ANALYZER, sidecarAnalyzer({ connection_names: ['pg'] }))).toBe(TRAFFIC_AGENT)
    expect(
      ruleTraffic(RULE_KIND_ANALYZER, sidecarAnalyzer({ connection_names: ['pg'], sidecar_targets: targets })),
    ).toBe(TRAFFIC_BOTH)
  })

  it('an unbound guardrail stays agent traffic: its one form writes both halves', () => {
    expect(ruleTraffic(RULE_KIND_GUARDRAIL, { sidecar_spec: {}, connection_ids: [] })).toBe(TRAFFIC_AGENT)
  })
})
