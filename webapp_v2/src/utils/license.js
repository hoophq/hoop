// Set by the gateway clock — never re-derive "expired" from expire_at here.
export const LICENSE_STATUS = {
  VALID: 'valid',
  EXPIRED: 'expired',
  INVALID: 'invalid',
}

// Unix seconds -> "Sep 18, 2026", same format as the other Settings tables.
export function formatLicenseDate(timestamp) {
  if (!timestamp) return '—'
  return new Date(timestamp * 1000).toLocaleDateString('en-US', {
    year: 'numeric',
    month: 'short',
    day: '2-digit',
  })
}

const DAY_MS = 24 * 60 * 60 * 1000

// Whole days left, rounded up so an expiry later today reads as 1, not 0.
export function daysUntilExpiration(expireAt) {
  if (!expireAt) return null
  return Math.ceil((expireAt * 1000 - Date.now()) / DAY_MS)
}

// The org holds an enterprise license, valid or not. An expired or unverified
// one gets LicenseBanner, never the free-plan upsell.
export function hasEnterpriseLicense(licenseInfo) {
  return licenseInfo?.type === 'enterprise'
}

const WEEK_MS = 7 * DAY_MS

// Closing the sidebar license upsell hides it for one week, for the person
// who closed it, in this browser: another admin on the same browser still
// sees it.
export const licenseCtaDismissedKey = (userId) => `license-cta-dismissed-at:${userId ?? ''}`

export function isLicenseCtaDismissed(dismissedAt, now = Date.now()) {
  return Boolean(dismissedAt) && now - dismissedAt < WEEK_MS
}
