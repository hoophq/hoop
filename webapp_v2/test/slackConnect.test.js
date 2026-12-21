import { describe, expect, it } from 'vitest'
import { canConnectSlack } from '@/features/SlackConnect/helpers'

const user = { id: 'u1', slack_id: '' }
const open = { available: true, linked: false }
const base = { user, status: open }

describe('canConnectSlack', () => {
  it('is true when Slack is available and the user has no Slack user', () => {
    expect(canConnectSlack(base)).toBe(true)
  })

  it.each([
    ['the user is not loaded', { user: null }],
    ['the user has a Slack user', { user: { id: 'u1', slack_id: 'U0123' } }],
    ['the status is not loaded', { status: null }],
    ['Slack is not available', { status: { available: false, linked: false } }],
    ['the gateway says linked', { status: { available: true, linked: true } }],
  ])('is false when %s', (_, patch) => {
    expect(canConnectSlack({ ...base, ...patch })).toBe(false)
  })
})
