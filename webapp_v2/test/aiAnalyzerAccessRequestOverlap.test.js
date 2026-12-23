import { describe, expect, it } from 'vitest'
import { accessRequestOverlap, formToPayload, riskFromRule, rolesInScope } from '@/pages/Features/AiSessionAnalyzer/helpers'

const rule = (name, access_type, connection_names = [], attributes = []) => ({
  name,
  access_type,
  connection_names,
  attributes,
})

describe('accessRequestOverlap', () => {
  it('flags a role a command rule names', () => {
    const rules = [rule('ar-cmd', 'command', ['pg-prod'])]
    expect(accessRequestOverlap(['pg-prod', 'pg-dev'], rules, [])).toEqual([
      { connectionName: 'pg-prod', rules: [{ rule: rules[0], byName: true, attributes: [] }] },
    ])
  })

  it('flags a jit_command rule', () => {
    const rules = [rule('ar-both', 'jit_command', ['pg-prod'])]
    expect(accessRequestOverlap(['pg-prod'], rules, [])).toHaveLength(1)
  })

  it('ignores a jit-only rule', () => {
    const rules = [rule('ar-jit', 'jit', ['pg-prod'])]
    expect(accessRequestOverlap(['pg-prod'], rules, [])).toEqual([])
  })

  it('ignores a sidecar rule', () => {
    const rules = [rule('ar-sidecar', 'sidecar', ['pg-prod'])]
    expect(accessRequestOverlap(['pg-prod'], rules, [])).toEqual([])
  })

  it('flags a role that shares an attribute with a command rule', () => {
    const rules = [rule('ar-attr', 'command', [], ['production'])]
    const attributes = [{ name: 'production', connection_names: ['pg-prod'] }]
    expect(accessRequestOverlap(['pg-prod', 'pg-dev'], rules, attributes)).toEqual([
      {
        connectionName: 'pg-prod',
        rules: [{ rule: rules[0], byName: false, attributes: ['production'] }],
      },
    ])
  })

  it('does not flag an attribute the role does not have', () => {
    const rules = [rule('ar-attr', 'command', [], ['production'])]
    const attributes = [{ name: 'production', connection_names: ['pg-other'] }]
    expect(accessRequestOverlap(['pg-prod'], rules, attributes)).toEqual([])
  })

  it('lists every covering rule once, sorted by name', () => {
    const rules = [
      rule('zeta', 'command', ['pg-prod'], ['production']),
      rule('alpha', 'command', ['pg-prod']),
    ]
    const attributes = [{ name: 'production', connection_names: ['pg-prod'] }]
    const [entry] = accessRequestOverlap(['pg-prod'], rules, attributes)
    expect(entry.rules.map((m) => m.rule.name)).toEqual(['alpha', 'zeta'])
    expect(entry.rules[1]).toMatchObject({ byName: true, attributes: ['production'] })
  })

  it('returns nothing without a selection or without rules', () => {
    expect(accessRequestOverlap([], [rule('a', 'command', ['x'])], [])).toEqual([])
    expect(accessRequestOverlap(['x'], [], [])).toEqual([])
    expect(accessRequestOverlap(['x'], undefined, undefined)).toEqual([])
  })
})

describe('rolesInScope', () => {
  const attributes = [
    { name: 'prod', connection_names: ['pg-prod', 'my-prod'] },
    { name: 'dev', connection_names: ['pg-dev'] },
    { name: 'empty' },
  ]

  it('adds the roles of the selected attributes, once', () => {
    expect(rolesInScope(['pg-prod'], ['prod', 'empty'], attributes)).toEqual(['pg-prod', 'my-prod'])
  })

  it('accepts a rule with neither field', () => {
    expect(rolesInScope(null, undefined, attributes)).toEqual([])
  })

  it('returns the listed roles without attributes', () => {
    expect(rolesInScope(['pg-prod'], [], attributes)).toEqual(['pg-prod'])
  })
})

describe('formToPayload', () => {
  const form = { name: 'r', description: '', connectionNames: [], customPrompt: '', agentic: false, risk: riskFromRule(null) }

  it('always sends the attributes, so clearing them removes them', () => {
    expect(formToPayload({ ...form, attributes: ['prod'] }).attributes).toEqual(['prod'])
    expect(formToPayload({ ...form, attributes: [] }).attributes).toEqual([])
  })
})
