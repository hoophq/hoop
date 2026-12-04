import { describe, expect, it } from 'vitest'
import {
  ENTITY_OPTIONS,
  PRESET_OPTIONS,
  entityOptionsFor,
  getPresetValues,
  presetFor,
  presetOptionsFor,
} from '@/pages/Features/DataMasking/helpers'
import { ENTITY_TYPES } from '@/pages/sidecarRuleVocabulary'
import { guardrailDirections, showsAgentFields } from '@/utils/ruleSupport'

// DES-260: an org without agents sees no agent field in the rule forms.
describe('showsAgentFields', () => {
  it('shows agent fields in an org with agents', () => {
    expect(showsAgentFields(true, false)).toBe(true)
  })

  it('hides agent fields in an org without agents', () => {
    expect(showsAgentFields(false, false)).toBe(false)
  })

  it('keeps them for a stored rule bound to agents, so the bindings can be removed', () => {
    expect(showsAgentFields(false, true)).toBe(true)
  })
})

describe('guardrailDirections', () => {
  it('offers Results only with agents', () => {
    expect(guardrailDirections('pattern_match', true).map((d) => d.value)).toEqual(['input', 'output'])
    expect(guardrailDirections('pattern_match', false).map((d) => d.value)).toEqual(['input'])
  })

  it('disables Results for a type the agent does not run', () => {
    expect(guardrailDirections('operation', true)[1].disabled).toBe(true)
  })
})

describe('entityOptionsFor', () => {
  it('lists every entity with agents', () => {
    expect(entityOptionsFor(true)).toEqual(ENTITY_OPTIONS)
  })

  it('lists only sidecar entities without agents', () => {
    expect(entityOptionsFor(false)).toEqual([...ENTITY_TYPES].sort())
  })

  it('keeps an entity the rule already has, so it can be removed', () => {
    const agentOnly = ENTITY_OPTIONS.find((e) => !ENTITY_TYPES.includes(e))
    expect(entityOptionsFor(false, [agentOnly])).toContain(agentOnly)
  })
})

describe('presetOptionsFor', () => {
  it('lists every preset with agents', () => {
    expect(presetOptionsFor(true)).toEqual(PRESET_OPTIONS)
  })

  // A preset the sidecar cannot fill whole would clear or half-fill the rule.
  it('lists only presets the sidecar fills whole without agents', () => {
    const options = presetOptionsFor(false)
    expect(options.length).toBeGreaterThan(0)
    expect(options.length).toBeLessThan(PRESET_OPTIONS.length)
    for (const { value } of options) {
      const values = getPresetValues(value)
      expect(values.length).toBeGreaterThan(0)
      expect(values.every((v) => ENTITY_TYPES.includes(v))).toBe(true)
      expect(presetFor(values)).toBe(value)
    }
  })
})
