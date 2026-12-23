import { expect, it, vi } from 'vitest'

const load = vi.fn(() => ({ track: vi.fn() }))
vi.mock('@segment/analytics-next', () => ({ AnalyticsBrowser: { load } }))
vi.stubGlobal('window', { location: { hostname: 'gateway.example.test' } })

const { track } = await import('@/services/analytics')

it('loads Segment without its Intercom destination, so initIntercom alone boots the messenger', () => {
  track('event')
  expect(load).toHaveBeenCalledOnce()
  expect(load.mock.calls[0][1]).toEqual({ integrations: { Intercom: false } })
})
