import { describe, expect, it, vi } from 'vitest'
import { problemsOf, routeMissing, saveRefusal, textAfterSave } from '@/pages/Sidecars/useYamlEditor'
import { boundRulesKey, missingLinks, rulesLookup } from '@/pages/Sidecars/ruleLookup'
import { downloadNote } from '@/pages/Sidecars/yamlDownload'

// The service module reads the session at import; these functions never call it.
vi.mock('@/services/sidecars', () => ({ sidecarsService: {} }))

const answer = (status, data) => ({ response: { status, data } })

describe('routeMissing', () => {
  it('reads a 404 with no message as a gateway without the editor (YED-12)', () => {
    expect(routeMissing(answer(404, '404 page not found'))).toBe(true)
    expect(routeMissing(answer(404, undefined))).toBe(true)
  })

  it('reads a 404 the editor answered as its own', () => {
    expect(routeMissing(answer(404, { message: 'sidecar not found' }))).toBe(false)
    expect(routeMissing(answer(422, {}))).toBe(false)
    expect(routeMissing(new Error('Network Error'))).toBe(false)
  })
})

describe('problemsOf', () => {
  it('answers the list of a refused save', () => {
    expect(problemsOf(answer(422, { message: 'm', problems: ['a', 'b'] }))).toEqual(['a', 'b'])
  })

  it('answers the message when there is no list', () => {
    expect(problemsOf(answer(422, { message: 'the YAML is larger than 1 MiB' }))).toEqual([
      'the YAML is larger than 1 MiB',
    ])
  })

  it('says what the limit is on a 413', () => {
    expect(problemsOf(answer(413, '')).at(0)).toContain('1 MiB')
  })

  it('answers nothing for an error with no answer', () => {
    expect(problemsOf(new Error('Network Error'))).toBeNull()
  })
})

describe('saveRefusal', () => {
  const refused = answer(422, { message: 'listener "pg": bad', problems: ['listener "pg": bad'] })

  it('shows a refusal of the text as its problems while the text is unchanged (YED-15)', () => {
    expect(saveRefusal(refused, true)).toEqual({ kind: 'problems', problems: ['listener "pg": bad'] })
    expect(saveRefusal(answer(413, {}), true).kind).toBe('problems')
  })

  it('reports the refusal of a text the admin changed since: the newer text has its own check', () => {
    expect(saveRefusal(refused, false)).toEqual({ kind: 'error' })
  })

  it('reports a refusal that is not about the text, and never shows it as a problem', () => {
    expect(saveRefusal(answer(404, { message: 'sidecar not found' }), true)).toEqual({ kind: 'error' })
    expect(saveRefusal(answer(403, { message: 'forbidden' }), true)).toEqual({ kind: 'error' })
    expect(saveRefusal(answer(412, { message: 'the YAML editor is off' }), true)).toEqual({ kind: 'error' })
    expect(saveRefusal(answer(500, { message: 'boom' }), true)).toEqual({ kind: 'error' })
    expect(saveRefusal(new Error('network'), true)).toEqual({ kind: 'error' })
  })

  it('reads a conflict and a gateway without the editor whatever the text', () => {
    expect(saveRefusal(answer(409, { revision: 'r2', message: 'changed' }), false)).toEqual({
      kind: 'conflict',
      revision: 'r2',
      message: 'changed',
    })
    expect(saveRefusal(answer(404, {}), false)).toEqual({ kind: 'missing' })
  })
})

describe('textAfterSave', () => {
  it('takes the stored text when the admin did not type during the save', () => {
    expect(textAfterSave('a: 1', 'a: 1', 'a: 1\n')).toBe('a: 1\n')
  })

  it('keeps what the admin typed during the save', () => {
    expect(textAfterSave('a: 1', 'a: 12', 'a: 1\n')).toBe('a: 12')
  })
})

describe('downloadNote', () => {
  it('says the stored configuration has no comments and no anchors (YED-09)', () => {
    expect(downloadNote(true)).toMatch(/no comments and no anchors/)
  })

  it('says a changed text is downloaded as it is in the editor', () => {
    expect(downloadNote(false)).toMatch(/text in the editor/)
    expect(downloadNote(false)).not.toMatch(/no comments/)
  })
})

describe('rulesLookup', () => {
  it('indexes both lists by rule name', () => {
    const rules = rulesLookup([{ name: 'g', id: '1' }], [{ name: 'm', id: '2' }])
    expect(rules.guardrail.get('g').id).toBe('1')
    expect(rules.datamasking.get('m').id).toBe('2')
  })

  it('reads a list that did not load as empty', () => {
    const rules = rulesLookup(undefined, [])
    expect(rules.guardrail.size).toBe(0)
    expect(rules.datamasking.size).toBe(0)
  })

  it('links nothing from a list whose last read failed, as the alert says', () => {
    const rules = rulesLookup([{ name: 'g', id: '1' }], [{ name: 'm', id: '2' }], { guardrail: true })
    expect(rules.guardrail.size).toBe(0)
    expect(rules.datamasking.get('m').id).toBe('2')
  })
})

describe('boundRulesKey', () => {
  it('changes when a save binds a new rule, so the lists are read again', () => {
    const before = boundRulesKey([])
    const after = boundRulesKey([
      { kind: 'datamasking', rule_name: 'hoop-default' },
      { kind: 'guardrail', rule_name: 'sql-block-destructive-ddl' },
    ])
    expect(after).not.toBe(before)
  })

  it('ignores order and analyzer rules, which need no lookup', () => {
    const a = boundRulesKey([
      { kind: 'guardrail', rule_name: 'g' },
      { kind: 'datamasking', rule_name: 'm' },
    ])
    const b = boundRulesKey([
      { kind: 'analyzer', rule_name: 'a' },
      { kind: 'datamasking', rule_name: 'm' },
      { kind: 'guardrail', rule_name: 'g' },
    ])
    expect(a).toBe(b)
  })
})

describe('missingLinks', () => {
  const bound = [
    { kind: 'guardrail', rule_name: 'g' },
    { kind: 'analyzer', rule_name: 'a' },
  ]

  it('names a failed list that has a bound rule', () => {
    expect(missingLinks({ guardrail: true, datamasking: true }, bound)).toEqual(['guardrail'])
  })

  it('is empty when the failed list has no bound rule', () => {
    expect(missingLinks({ guardrail: false, datamasking: true }, bound)).toEqual([])
  })
})
