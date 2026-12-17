import { describe, expect, it } from 'vitest'
import { formToListener, integerInput, listenerToForm, setPath, validateListener } from '@/pages/Sidecars/listeners'
import { Field } from '@/pages/Sidecars/components/ListenerForm'
import { LISTENER_FIELDS } from '@/pages/Sidecars/schema'

const lane = (extra) =>
  listenerToForm({ name: 'appdb', protocol: 'postgres', listen: '127.0.0.1:15432', upstream: 'db:5432', ...extra })

describe('max_conns', () => {
  it('saves -1, which is unlimited', () => {
    expect(validateListener(lane({ max_conns: -1 })).max_conns).toBeUndefined()
    expect(formToListener(lane({ max_conns: -1 })).max_conns).toBe(-1)
  })

  // Typing "-1" into Mantine's NumberInput calls onChange with the string '-'
  // (not a valid number yet), then with the number -1.
  it('keeps the minus sign while -1 is typed', () => {
    let form = lane({})
    form = setPath(form, 'max_conns', integerInput('-'))
    expect(form.max_conns).toBe('-')
    expect(validateListener(form).max_conns).toBe('Enter a whole number.')
    form = setPath(form, 'max_conns', integerInput(-1))
    expect(validateListener(form).max_conns).toBeUndefined()
    expect(formToListener(form).max_conns).toBe(-1)
  })

  // The input ListenerForm renders for max_conns passes Mantine's values on
  // through integerInput: the '-' reaches the form, then -1.
  it('wires the max_conns input to keep the minus sign', () => {
    const field = LISTENER_FIELDS.find((f) => f.key === 'max_conns')
    const got = []
    const input = Field({ field, path: 'max_conns', form: lane({}), setField: (path, v) => got.push([path, v]), errors: {} })
    expect(input.props.min).toBe(-1)
    input.props.onChange('-')
    input.props.onChange(-1)
    expect(got).toEqual([['max_conns', '-'], ['max_conns', -1]])
  })

  it('reads a cleared field as 0, the default', () => {
    expect(integerInput('')).toBe(0)
  })

  it('drops 0, which the sidecar reads as the default of 200', () => {
    expect(formToListener(lane({ max_conns: 0 })).max_conns).toBeUndefined()
  })

  it('refuses a value below -1', () => {
    expect(validateListener(lane({ max_conns: -2 })).max_conns).toBe('Cannot be below -1.')
  })

  it('still refuses a negative value on another integer field', () => {
    expect(validateListener(lane({ idle_timeout_sec: -1 })).idle_timeout_sec).toBe('Cannot be negative.')
  })
})
