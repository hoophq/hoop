import { describe, expect, it, vi } from 'vitest'
import { isSetupPending } from '@/services/auth'

vi.mock('@/services/api', () => ({ default: {} }))

// /publicserverinfo answers setup_required only for a single-tenant instance
// with no user (gateway/api/publicserverinfo).
describe('isSetupPending', () => {
  it('is true for a local or SAML instance with no user', () => {
    expect(isSetupPending({ auth_method: 'local', setup_required: true })).toBe(true)
    expect(isSetupPending({ auth_method: 'saml', setup_required: true })).toBe(true)
    expect(isSetupPending({ setup_required: true })).toBe(true)
  })

  it('is false for OIDC: the IdP callback makes the first user', () => {
    expect(isSetupPending({ auth_method: 'oidc', setup_required: true })).toBe(false)
  })

  it('is false once the instance has a user, and for multi-tenant', () => {
    expect(isSetupPending({ auth_method: 'local', setup_required: false })).toBe(false)
    expect(isSetupPending({ auth_method: 'oidc' })).toBe(false)
    expect(isSetupPending(null)).toBe(false)
  })
})
