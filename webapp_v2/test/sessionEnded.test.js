import { describe, expect, it } from 'vitest'
import { SESSION_ENDED_WINDOW_MS, sessionJustEnded } from '@/pages/Auth/Login/sessionEnded'

const NOW = 1_800_000_000_000

describe('sessionJustEnded', () => {
  it('is true for an app page saved a moment ago', () => {
    expect(sessionJustEnded('/connections', NOW - 2000, false, NOW)).toBe(true)
    expect(sessionJustEnded('/sessions/42?tab=logs', NOW, true, NOW)).toBe(true)
  })

  it('is true for the root when the session just ended there', () => {
    expect(sessionJustEnded('/', NOW - 2000, true, NOW)).toBe(true)
  })

  it('is false for the root with no ended session: people from hoop.dev', () => {
    expect(sessionJustEnded('/', NOW, false, NOW)).toBe(false)
    expect(sessionJustEnded('/?ref=hoop.dev', NOW, false, NOW)).toBe(false)
  })

  it('is false once the return address is older than the window', () => {
    expect(sessionJustEnded('/connections', NOW - SESSION_ENDED_WINDOW_MS, true, NOW)).toBe(false)
    expect(sessionJustEnded('/', NOW - 3 * 60 * 60 * 1000, true, NOW)).toBe(false)
  })

  it('is false with no time, as the legacy app saves', () => {
    expect(sessionJustEnded('/connections', null, false, NOW)).toBe(false)
  })

  it('is false for no address and for a time in the future', () => {
    expect(sessionJustEnded(null, NOW, true, NOW)).toBe(false)
    expect(sessionJustEnded('/connections', NOW + 5000, true, NOW)).toBe(false)
  })
})
