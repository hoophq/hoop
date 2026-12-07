import { beforeEach, describe, expect, it, vi } from 'vitest'

const getCurrentUser = vi.fn()
const getSlackLink = vi.fn()
const setUser = vi.fn()
vi.mock('@/services/auth', () => ({ authService: { getCurrentUser: () => getCurrentUser() } }))
vi.mock('@/services/users', () => ({ usersService: { getSlackLink: () => getSlackLink() } }))
vi.mock('@/stores/useUserStore', () => ({ useUserStore: { getState: () => ({ setUser }) } }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: vi.fn() } }))
vi.mock('@/utils/snackbar', () => ({ showSnackbar: vi.fn() }))

const { useSlackConnectStore } = await import('@/features/SlackConnect/store')
const { canConnectSlack } = await import('@/features/SlackConnect/helpers')

describe('markLinked', () => {
  beforeEach(() => {
    useSlackConnectStore.getState().reset()
    setUser.mockClear()
  })

  it('hides the menu item once /slack/user/new saved the link', async () => {
    getSlackLink.mockResolvedValue({ data: { available: true, linked: false } })
    await useSlackConnectStore.getState().loadStatus('u1')
    const before = { id: 'u1', slack_id: '' }
    expect(canConnectSlack({ user: before, status: useSlackConnectStore.getState().status })).toBe(true)

    getCurrentUser.mockResolvedValue({ id: 'u1', slack_id: 'S1' })
    expect(await useSlackConnectStore.getState().markLinked()).toBe(true)
    expect(setUser).toHaveBeenCalledWith({ id: 'u1', slack_id: 'S1' })
    expect(canConnectSlack({ user: before, status: useSlackConnectStore.getState().status })).toBe(false)
  })

  it('drops the answer for a user that signed out meanwhile', async () => {
    let answer
    getCurrentUser.mockReturnValue(new Promise((resolve) => (answer = resolve)))
    const pending = useSlackConnectStore.getState().markLinked()
    useSlackConnectStore.getState().reset()
    answer({ id: 'u1', slack_id: 'S1' })
    expect(await pending).toBe(false)
    expect(setUser).not.toHaveBeenCalled()
    expect(useSlackConnectStore.getState().status).toBeNull()
  })
})
