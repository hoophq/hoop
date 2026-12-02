import { describe, expect, it } from 'vitest'
import {
  dayToIso,
  filtersFromSearch,
  sessionSource,
  sessionVerdict,
} from '@/pages/Sessions/helpers'

describe('sessionVerdict', () => {
  it('is allowed by default', () => {
    expect(sessionVerdict({})).toBe('allowed')
  })

  it('is held while the approval is pending', () => {
    expect(sessionVerdict({ review: { status: 'PENDING' }, guardrails_info: [{}] })).toBe('held')
  })

  it.each([
    ['a guardrail', { guardrails_info: [{ rule_name: 'r' }] }],
    ['the AI Analyzer', { ai_analysis: { action: 'block_execution' } }],
    ['a rejected approval', { review: { status: 'REJECTED' } }],
    ['the HTTP AI Analyzer', { metrics: { ai_analyzer: { blocked_count: 2 } } }],
    ['the sidecar', { metadata: { sidecar: { denied_count: 1 } } }],
  ])('is denied by %s', (_, session) => {
    expect(sessionVerdict(session)).toBe('denied')
  })

  it('is masked when Hoop redacted data', () => {
    expect(sessionVerdict({ metrics: { data_masking: { total_redact_count: 3 } } })).toBe('masked')
    expect(sessionVerdict({ metrics: { data_masking: { info_types: { EMAIL: 1 } } } })).toBe('masked')
    expect(sessionVerdict({ metrics: { data_analyzer: { EMAIL: 1 } } })).toBe('masked')
  })

  it('is not masked by an empty masking metric', () => {
    expect(sessionVerdict({ metrics: { data_masking: { total_redact_count: 0, info_types: {} } } })).toBe('allowed')
  })
})

describe('sessionSource', () => {
  it('reads the identity type', () => {
    expect(sessionSource({ identity_type: 'sidecar' })).toBe('sidecar')
    expect(sessionSource({ identity_type: 'user' })).toBe('agent')
    expect(sessionSource({ identity_type: 'machine' })).toBe('agent')
  })
})

describe('filters', () => {
  it('keeps only the gateway filters that have a value', () => {
    const params = new URLSearchParams('status=open&verb=connect&user=&foo=bar&review.status=PENDING')
    expect(filtersFromSearch(params)).toEqual({ status: 'open', verb: 'connect', 'review.status': 'PENDING' })
  })

  it('spans whole days in UTC', () => {
    expect(dayToIso('2026-12-01', false)).toBe('2026-12-01T00:00:00.000Z')
    expect(dayToIso('2026-12-02', true)).toBe('2026-12-02T23:59:59.000Z')
    expect(dayToIso(null, true)).toBeNull()
  })
})
