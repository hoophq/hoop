import { describe, expect, it } from 'vitest'
import { SESSION_ENDED_WINDOW_MS, sessionJustEnded } from '@/pages/Auth/Login/sessionEnded'

const NOW = 1_800_000_000_000

describe('sessionJustEnded', () => {
  it('is true for an app page saved a moment ago', () => {
    expect(sessionJustEnded('/connections', NOW - 2000, NOW)).toBe(true)
    expect(sessionJustEnded('/sessions/42?tab=logs', NOW, NOW)).toBe(true)
  })

  it('is false once the return address is older than the window', () => {
    expect(sessionJustEnded('/connections', NOW - SESSION_ENDED_WINDOW_MS, NOW)).toBe(false)
    expect(sessionJustEnded('/connections', NOW - 3 * 60 * 60 * 1000, NOW)).toBe(false)
  })

  it('is false with no time, as the legacy app saves', () => {
    expect(sessionJustEnded('/connections', null, NOW)).toBe(false)
  })

  it('is false for the root and for no address', () => {
    expect(sessionJustEnded('/', NOW, NOW)).toBe(false)
    expect(sessionJustEnded('/?ref=hoop.dev', NOW, NOW)).toBe(false)
    expect(sessionJustEnded(null, NOW, NOW)).toBe(false)
  })

  it('is false for a time in the future', () => {
    expect(sessionJustEnded('/connections', NOW + 5000, NOW)).toBe(false)
  })
})
