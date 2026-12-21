import { describe, expect, it, vi } from 'vitest'
import { problemsOf, routeMissing } from '@/pages/Sidecars/useYamlEditor'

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
