import { describe, expect, it } from 'vitest'
import { listenerNameLines, placeProblems } from '@/pages/Sidecars/yamlProblems'

// The shape the gateway's renderer writes (sidecar/config/yaml Render).
const RENDERED = `log_level: info
guardrails:
  rules:
    - name: no-drop
      type: operation
listeners:
  - name: pg-prod
    protocol: postgres
    listen: 0.0.0.0:15432
    guardrails:
      rules:
        - name: pg-prod-rule
  - name: billing
    protocol: mysql
    listen: 0.0.0.0:13306
`

describe('listenerNameLines', () => {
  it('finds the name line of each listener, not of its rules', () => {
    expect([...listenerNameLines(RENDERED)]).toEqual([
      ['pg-prod', 7],
      ['billing', 13],
    ])
  })

  it('reads a name that is not the first key of the item', () => {
    const text = 'listeners:\n  - protocol: postgres\n    name: "pg"\n'
    expect(listenerNameLines(text).get('pg')).toBe(3)
  })

  it('finds nothing without a top-level listeners key', () => {
    expect(listenerNameLines('guardrails:\n  - name: x\n').size).toBe(0)
  })
})

describe('placeProblems', () => {
  it('puts a YAML syntax error on the line the parser names', () => {
    const { lined, unlined } = placeProblems(RENDERED, [
      'parse yaml: yaml: line 4: mapping values are not allowed in this context',
    ])
    expect(lined).toEqual([{ line: 4, message: expect.stringContaining('line 4') }])
    expect(unlined).toEqual([])
  })

  it('puts an unknown key on the first line that sets it', () => {
    const text = RENDERED.replace('    protocol: mysql', '    protocl: mysql')
    const { lined } = placeProblems(text, ['invalid sidecar configuration: json: unknown field "protocl"'])
    expect(lined).toEqual([{ line: 14, message: expect.any(String) }])
  })

  it('puts a problem that starts with a listener name on its name line', () => {
    const { lined } = placeProblems(RENDERED, ['billing: max_conns -2 is below -1'])
    expect(lined).toEqual([{ line: 13, message: 'billing: max_conns -2 is below -1' }])
  })

  it('reads the listener name the gateway quotes', () => {
    const message = 'listener "pg-prod": entity "EMAIL_ADDRESS" is masked by both "a" and "b"'
    const { lined } = placeProblems(RENDERED, [message])
    expect(lined).toEqual([{ line: 7, message }])
  })

  it('prefers the longest listener name', () => {
    const text = 'listeners:\n  - name: pg\n  - name: pg-replica\n'
    const { lined } = placeProblems(text, ['pg-replica: upstream is required'])
    expect(lined[0].line).toBe(3)
  })

  it('leaves any other problem without a line', () => {
    const { lined, unlined } = placeProblems(RENDERED, [
      'the configuration authors 3 mask rules; the free plan allows 1',
      'invalid sidecar configuration: json: unknown field "nowhere"',
    ])
    expect(lined).toEqual([])
    expect(unlined).toHaveLength(2)
  })

  it('drops a line past the end of the text to the list above it', () => {
    const { lined, unlined } = placeProblems('a: 1\n', ['yaml: line 40: did not find expected key'])
    expect(lined).toEqual([])
    expect(unlined).toHaveLength(1)
  })
})
