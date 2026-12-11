import { describe, expect, it } from 'vitest'
import { hasEnterpriseLicense, isLicenseCtaDismissed, licenseCtaDismissedKey } from '@/utils/license'

// The sidebar upsell shows only when this is false.
describe('hasEnterpriseLicense', () => {
  it('is true for any enterprise license, valid or not', () => {
    expect(hasEnterpriseLicense({ type: 'enterprise', is_valid: true })).toBe(true)
    expect(hasEnterpriseLicense({ type: 'enterprise', is_valid: false, status: 'expired' })).toBe(true)
  })

  it('is false with no license or the OSS default', () => {
    expect(hasEnterpriseLicense({ type: 'oss', is_valid: true })).toBe(false)
    expect(hasEnterpriseLicense(null)).toBe(false)
    expect(hasEnterpriseLicense(undefined)).toBe(false)
  })
})

describe('isLicenseCtaDismissed', () => {
  const now = Date.UTC(2026, 11, 4)
  const day = 24 * 60 * 60 * 1000

  it('is false when never closed', () => {
    expect(isLicenseCtaDismissed(null, now)).toBe(false)
  })

  it('is true for one week after closing', () => {
    expect(isLicenseCtaDismissed(now, now)).toBe(true)
    expect(isLicenseCtaDismissed(now - 6 * day, now)).toBe(true)
  })

  it('is false once a week has passed', () => {
    expect(isLicenseCtaDismissed(now - 7 * day, now)).toBe(false)
    expect(isLicenseCtaDismissed(now - 30 * day, now)).toBe(false)
  })
})

describe('licenseCtaDismissedKey', () => {
  it('is one key per person', () => {
    expect(licenseCtaDismissedKey('u1')).not.toBe(licenseCtaDismissedKey('u2'))
  })
})
