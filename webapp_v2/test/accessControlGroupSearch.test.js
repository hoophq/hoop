import { describe, expect, it } from 'vitest'
import { matchesGroupName } from '@/pages/Features/AccessControl/helpers'

describe('matchesGroupName', () => {
  it('matches every group when the term is blank', () => {
    expect(matchesGroupName('sre', '')).toBe(true)
    expect(matchesGroupName('sre', '   ')).toBe(true)
    expect(matchesGroupName('sre', undefined)).toBe(true)
  })

  it('matches a part of the name, ignoring case and outer spaces', () => {
    expect(matchesGroupName('Data-Platform-RO', 'platform')).toBe(true)
    expect(matchesGroupName('data-platform-ro', ' PLATFORM ')).toBe(true)
  })

  it('rejects a name that does not contain the term', () => {
    expect(matchesGroupName('sre', 'dba')).toBe(false)
  })
})
