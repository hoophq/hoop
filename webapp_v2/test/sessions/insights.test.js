import { describe, expect, it } from 'vitest'
import {
  actionLabel,
  blockedMessage,
  categoriesText,
  checkStatus,
  infoTypeLabel,
  itemsText,
  maskingAnalytics,
  sidecarDecisions,
} from '@/features/SessionDetails/insights/helpers'

describe('blockedMessage', () => {
  it('counts forbidden keywords for a deny-words rule', () => {
    expect(blockedMessage('deny_words_list', 'input', ['DELETE'])).toBe('Query blocked: 1 forbidden keyword detected')
    expect(blockedMessage('deny_words_list', 'output', ['a', 'b'])).toBe(
      'Response blocked: 2 forbidden keywords detected',
    )
  })

  it('names a pattern violation and falls back for other rules', () => {
    expect(blockedMessage('pattern_match', 'output')).toBe('Response blocked: pattern violation detected')
    expect(blockedMessage('sidecar', undefined)).toBe('Query blocked')
  })
})

describe('maskingAnalytics', () => {
  const report = {
    items: [
      { info_type: 'PHONE_NUMBER', redact_total: 2 },
      { info_type: 'EMAIL_ADDRESS', redact_total: 2 },
    ],
    total_redact_count: 4,
  }

  it('reads the report when it has data', () => {
    expect(maskingAnalytics(report, {})).toEqual({
      items: [
        { infoType: 'PHONE_NUMBER', count: 2 },
        { infoType: 'EMAIL_ADDRESS', count: 2 },
      ],
      total: 4,
    })
  })

  it('splits the joined info type of a sidecar report (G3)', () => {
    const sidecar = { items: [{ info_type: 'email+ssn', redact_total: 3 }], total_redact_count: 3 }
    expect(maskingAnalytics(sidecar, {})).toEqual({
      items: [
        { infoType: 'email', count: 3 },
        { infoType: 'ssn', count: 3 },
      ],
      total: 3,
    })
  })

  it('falls back to the agent metrics, then to the sidecar metrics', () => {
    const empty = { items: [], total_redact_count: 0 }
    expect(maskingAnalytics(empty, { metrics: { data_analyzer: { PERSON: 2 } } })).toEqual({
      items: [{ infoType: 'PERSON', count: 2 }],
      total: 2,
    })
    expect(maskingAnalytics(null, { metrics: { data_masking: { info_types: { 'email+ssn': 3 } } } })).toEqual({
      items: [
        { infoType: 'email', count: 3 },
        { infoType: 'ssn', count: 3 },
      ],
      total: 3,
    })
    expect(
      maskingAnalytics(null, { metrics: { data_masking: { info_types: { 'email+ssn': 3, email: 2 } } } }),
    ).toEqual({
      items: [
        { infoType: 'email', count: 5 },
        { infoType: 'ssn', count: 3 },
      ],
      total: 5,
    })
    expect(maskingAnalytics(null, {})).toEqual({ items: [], total: 0 })
  })
})

describe('masking texts', () => {
  it('labels info types', () => {
    expect(infoTypeLabel('EMAIL_ADDRESS')).toBe('Email Address')
    expect(infoTypeLabel('date-of-birth')).toBe('Date of Birth')
  })

  it('summarizes categories closed and lists them open', () => {
    const items = [{ infoType: 'PERSON' }, { infoType: 'EMAIL_ADDRESS' }, { infoType: 'PHONE_NUMBER' }]
    expect(categoriesText(items, { full: false })).toBe('3 (Person + 2 more)')
    expect(categoriesText(items.slice(0, 1), { full: false })).toBe('1 (Person)')
    expect(categoriesText(items, { full: true })).toBe('3 (Person, Email Address, Phone Number)')
    expect(categoriesText([], { full: false })).toBe('0')
    expect(categoriesText([], { full: true })).toBe('-')
  })

  it('pluralizes the volume, zero included', () => {
    expect(itemsText(0)).toBe('0 items')
    expect(itemsText(1)).toBe('1 item')
    expect(itemsText(6)).toBe('6 items')
  })
})

describe('sidecar AI decisions', () => {
  it('reads the decisions and the dropped count off the session', () => {
    const decisions = [{ seq: 2, risk_level: 'high' }]
    const sidecar = (meta) => ({ origin: 'sidecar', metadata: { sidecar: meta } })
    expect(sidecarDecisions(sidecar({ ai_decisions: decisions, ai_decisions_dropped: 3 }))).toEqual({
      decisions,
      dropped: 3,
    })
    expect(sidecarDecisions(sidecar({ ai_decisions: 'x' }))).toEqual({ decisions: [], dropped: 0 })
    expect(sidecarDecisions(sidecar({ ai_decisions: [null, 'x', [1], { seq: 1 }] }))).toEqual({
      decisions: [{ seq: 1 }],
      dropped: 0,
    })
    expect(sidecarDecisions({ origin: 'sidecar' })).toEqual({ decisions: [], dropped: 0 })
  })

  it('reads no decisions off a session the sidecar did not write', () => {
    const forged = { metadata: { sidecar: { ai_decisions: [{ seq: 1, risk_level: 'low' }] } } }
    expect(sidecarDecisions({ ...forged, origin: 'webapp' })).toEqual({ decisions: [], dropped: 0 })
    expect(sidecarDecisions(forged)).toEqual({ decisions: [], dropped: 0 })
  })

  it('names each check status in words', () => {
    expect(checkStatus('ran')).toEqual({ label: 'Ran', color: 'green' })
    expect(checkStatus('skipped')).toEqual({ label: 'Did not run', color: 'gray' })
    expect(checkStatus('failed').color).toBe('red')
    expect(checkStatus('later')).toEqual({ label: 'later', color: 'gray' })
  })

  it('labels the actions as the rule form does', () => {
    expect(actionLabel('require_review')).toBe('Hold for approval')
    expect(actionLabel('require_approval')).toBe('Hold for approval')
    expect(actionLabel('block')).toBe('Block')
    expect(actionLabel('new')).toBe('new')
  })
})
