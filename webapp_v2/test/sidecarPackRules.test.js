import { describe, expect, it } from 'vitest'
import { attributesKnown, packRuleCounts } from '@/pages/Sidecars/packRules'

describe('packRuleCounts', () => {
  const pack = 'hoop_protection_profile-protection_high'
  const rules = [
    { attribute_name: pack, rule_name: 'a', listeners: ['appdb'], skipped: [] },
    { attribute_name: pack, rule_name: 'b', listeners: [], skipped: [{ listener: 'appdb', reason: 'agent_only' }] },
    { attribute_name: pack, rule_name: 'c', listeners: [], skipped: [{ listener: 'appdb', reason: 'over_plan_limit' }] },
    { attribute_name: pack, rule_name: 'e', listeners: [], skipped: [{ listener: 'appdb', reason: 'not_for_protocol' }] },
    { attribute_name: 'team', rule_name: 'd', listeners: ['appdb'], skipped: [] },
  ]

  it('counts the pack rules only, by what the sidecar does with them', () => {
    expect(packRuleCounts(rules, pack)).toEqual({ runs: 1, otherProtocol: 1, gatewayOnly: 1, skipped: 1 })
  })

  it('reads an empty list as zero, and rules not read as unknown', () => {
    expect(packRuleCounts([], pack)).toEqual({ runs: 0, otherProtocol: 0, gatewayOnly: 0, skipped: 0 })
    expect(packRuleCounts(undefined, pack)).toBeNull()
    expect(packRuleCounts(null, pack)).toBeNull()
  })
})

describe('attributesKnown', () => {
  it('trusts only a list the gateway read', () => {
    expect(attributesKnown({ attributes: [] })).toBe(true)
    expect(attributesKnown({ attributes: ['team'] })).toBe(true)
    expect(attributesKnown({ attributes: null })).toBe(false)
    expect(attributesKnown({})).toBe(false)
    expect(attributesKnown({ attributes: null, attributes_unavailable: true })).toBe(false)
  })
})
