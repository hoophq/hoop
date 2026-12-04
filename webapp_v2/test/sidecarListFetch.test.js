import { describe, expect, it, vi } from 'vitest'

const list = vi.fn()
vi.mock('@/services/sidecars', () => ({ sidecarsService: { list: (...a) => list(...a) } }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: () => () => {} } }))

const { useSidecarStore } = await import('@/stores/useSidecarStore')

describe('fetchSidecars', () => {
  it('answers two calls at mount with one read', async () => {
    let answer
    list.mockReturnValueOnce(new Promise((resolve) => (answer = resolve)))
    const first = useSidecarStore.getState().fetchSidecars()
    const second = useSidecarStore.getState().fetchSidecars()
    expect(list).toHaveBeenCalledTimes(1)
    expect(useSidecarStore.getState().loading).toBe(true)
    answer({ data: [{ id: 's1' }] })
    await Promise.all([first, second])
    expect(useSidecarStore.getState().sidecars).toEqual([{ id: 's1' }])
    expect(useSidecarStore.getState().loading).toBe(false)
  })

  it('reads again once the earlier read is over', async () => {
    list.mockResolvedValue({ data: [] })
    await useSidecarStore.getState().fetchSidecars()
    const calls = list.mock.calls.length
    await useSidecarStore.getState().fetchSidecars()
    expect(list.mock.calls.length).toBe(calls + 1)
  })
})
