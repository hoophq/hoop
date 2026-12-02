import { create } from 'zustand'
import { sessionsService } from '@/services/sessions'
import { usersService } from '@/services/users'
import { useAuthStore } from '@/stores/useAuthStore'
import { isLiveFilter } from './helpers'

export const PAGE_SIZE = 20

const EMPTY = {
  sessions: [],
  hasNextPage: false,
  // Only the Live filter asks for a total: index_sessions_open keeps it cheap.
  liveTotal: null,
  // 'idle' | 'loading' | 'success' | 'error'
  status: 'idle',
  error: null,
  loadingMore: false,
  filters: {},
}

export const useSessionsListStore = create((set, get) => ({
  ...EMPTY,
  // Bumped by every fetch and the logout reset: a late response is dropped.
  requestId: 0,

  reset: () => set((state) => ({ ...EMPTY, users: [], requestId: state.requestId + 1 })),

  fetchSessions: async (filters) => {
    const requestId = get().requestId + 1
    set({ requestId, status: 'loading', error: null, loadingMore: false, filters })
    const live = isLiveFilter(filters)
    try {
      const { data } = await sessionsService.list({
        ...filters,
        limit: PAGE_SIZE,
        offset: 0,
        count: live ? 'exact' : 'none',
      })
      set((state) =>
        state.requestId === requestId
          ? {
              sessions: data?.data ?? [],
              hasNextPage: Boolean(data?.has_next_page),
              liveTotal: live ? (data?.total ?? null) : null,
              status: 'success',
            }
          : {},
      )
    } catch (error) {
      set((state) =>
        state.requestId === requestId
          ? { status: 'error', error: error?.response?.data?.message ?? null }
          : {},
      )
    }
  },

  // The User filter: { id, email }. A role that cannot list users gets an
  // empty filter, as in the legacy list.
  users: [],
  fetchUsers: async () => {
    try {
      const { data } = await usersService.list()
      set({ users: (Array.isArray(data) ? data : []).filter((u) => u.email).map((u) => ({ id: u.id, email: u.email })) })
    } catch {
      set({ users: [] })
    }
  },

  // Returns false when the page failed, so the page can say so.
  fetchMore: async () => {
    const { filters, sessions, loadingMore, hasNextPage } = get()
    if (loadingMore || !hasNextPage) return true
    const requestId = get().requestId + 1
    set({ requestId, loadingMore: true })
    try {
      const { data } = await sessionsService.list({
        ...filters,
        limit: PAGE_SIZE,
        offset: sessions.length,
        count: 'none',
      })
      set((state) =>
        state.requestId === requestId
          ? {
              sessions: [...state.sessions, ...(data?.data ?? [])],
              hasNextPage: Boolean(data?.has_next_page),
              loadingMore: false,
            }
          : { loadingMore: false },
      )
      return true
    } catch {
      set({ loadingMore: false })
      return false
    }
  },
}))

// Module state outlives a logout: clear it so the next user does not see it.
useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) {
    useSessionsListStore.getState().reset()
  }
})
