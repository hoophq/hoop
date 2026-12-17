import { beforeEach, describe, expect, it, vi } from 'vitest'

const getCurrentUser = vi.fn()
const getSlackLink = vi.fn()
let currentUser
const setUser = vi.fn((user) => (currentUser = user))
vi.mock('@/services/auth', () => ({ authService: { getCurrentUser: () => getCurrentUser() } }))
vi.mock('@/services/users', () => ({ usersService: { getSlackLink: () => getSlackLink() } }))
vi.mock('@/stores/useUserStore', () => ({ useUserStore: { getState: () => ({ user: currentUser, setUser }) } }))
vi.mock('@/stores/useAuthStore', () => ({ useAuthStore: { subscribe: vi.fn() } }))
vi.mock('@/utils/snackbar', () => ({ showSnackbar: vi.fn() }))

const { useSlackConnectStore } = await import('@/features/SlackConnect/store')
const { canConnectSlack } = await import('@/features/SlackConnect/helpers')

describe('markLinked', () => {
  beforeEach(async () => {
    useSlackConnectStore.getState().reset()
    setUser.mockClear()
    getCurrentUser.mockClear()
    currentUser = { id: 'u1', role: 'admin', slack_id: '' }
    getSlackLink.mockResolvedValue({ data: { available: true, linked: false } })
    await useSlackConnectStore.getState().loadStatus('u1')
  })

  it('hides the menu item once /slack/user/new saved the link', () => {
    expect(canConnectSlack({ user: currentUser, status: useSlackConnectStore.getState().status })).toBe(true)
    useSlackConnectStore.getState().markLinked('u1', 'S1')
    expect(currentUser).toEqual({ id: 'u1', role: 'admin', slack_id: 'S1' })
    expect(canConnectSlack({ user: currentUser, status: useSlackConnectStore.getState().status })).toBe(false)
    expect(getCurrentUser).not.toHaveBeenCalled()
  })

  it('leaves another account alone when the user changed during the save', () => {
    currentUser = { id: 'u2', slack_id: '' }
    useSlackConnectStore.getState().markLinked('u1', 'S1')
    expect(setUser).not.toHaveBeenCalled()
    expect(useSlackConnectStore.getState().status.linked).toBe(false)
  })
})
