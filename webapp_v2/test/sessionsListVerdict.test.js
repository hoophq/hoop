import { describe, expect, it } from 'vitest'
import {
  dayToIso,
  filtersFromSearch,
  inputTooLong,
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
  })

  it('is not masked by detected data alone', () => {
    expect(sessionVerdict({ metrics: { data_analyzer: { EMAIL: 1 } } })).toBe('allowed')
  })

  it('is ready when approved and not run yet', () => {
    expect(sessionVerdict({ status: 'ready', review: { status: 'APPROVED' } })).toBe('ready')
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

  it('keeps the gateway filters the page has no control for', () => {
    const params = new URLSearchParams('batch_id=b1&correlation_id=c1&tag_selector=env%3Dprod&review.approver=a%40x.io')
    expect(filtersFromSearch(params)).toEqual({
      batch_id: 'b1',
      correlation_id: 'c1',
      tag_selector: 'env=prod',
      'review.approver': 'a@x.io',
    })
  })

  it('measures the query text in UTF-8 bytes', () => {
    expect(inputTooLong('a'.repeat(256))).toBe(false)
    expect(inputTooLong('é'.repeat(200))).toBe(true)
  })

  it('spans whole local days', () => {
    expect(dayToIso('2026-12-01', false)).toBe(new Date(2026, 11, 1).toISOString())
    expect(dayToIso('2026-12-02', true)).toBe(new Date(2026, 11, 2, 23, 59, 59, 999).toISOString())
    expect(dayToIso(null, true)).toBeNull()
  })
})
