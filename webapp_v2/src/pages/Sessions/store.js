import { create } from 'zustand'
import { sessionsService } from '@/services/sessions'
import { usersService } from '@/services/users'
import { useAuthStore } from '@/stores/useAuthStore'
import { canPage, fetchSessionsByIds, readWindow } from './fetch'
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
  // { ids, status: 'loading' | 'success', sessions, failed }; replaces the list.
  idSearch: null,
}

export const useSessionsListStore = create((set, get) => ({
  ...EMPTY,
  // Bumped by every fetch and the logout reset: a late response is dropped.
  requestId: 0,

  // The same for the User filter, so a late answer cannot bring back the
  // previous account's emails after a logout.
  usersRequestId: 0,
  idsRequestId: 0,

  reset: () =>
    set((state) => ({
      ...EMPTY,
      users: [],
      requestId: state.requestId + 1,
      usersRequestId: state.usersRequestId + 1,
      idsRequestId: state.idsRequestId + 1,
    })),

  // hasNextPage goes false at once: Load more never pages the previous filters.
  fetchSessions: async (filters) => {
    const requestId = get().requestId + 1
    set({ requestId, status: 'loading', error: null, loadingMore: false, hasNextPage: false, filters })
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
    const usersRequestId = get().usersRequestId + 1
    set({ usersRequestId })
    const current = () => get().usersRequestId === usersRequestId
    try {
      const { data } = await usersService.list()
      if (!current()) return
      set({ users: (Array.isArray(data) ? data : []).filter((u) => u.email).map((u) => ({ id: u.id, email: u.email })) })
    } catch {
      if (current()) set({ users: [] })
    }
  },

  refresh: async () => {
    const { filters, sessions, status } = get()
    if (status !== 'success') return
    const requestId = get().requestId + 1
    set({ requestId, loadingMore: false })
    const live = isLiveFilter(filters)
    try {
      const page = await readWindow(filters, Math.max(sessions.length, PAGE_SIZE), {
        count: live ? 'exact' : 'none',
      })
      set((state) =>
        state.requestId === requestId
          ? { sessions: page.sessions, hasNextPage: page.hasNextPage, liveTotal: live ? page.total : null }
          : {},
      )
    } catch {
      // The rows stay on screen.
    }
  },

  searchIds: async (ids) => {
    const idsRequestId = get().idsRequestId + 1
    if (ids.length === 0) {
      set({ idsRequestId, idSearch: null })
      return []
    }
    set({ idsRequestId, idSearch: { ids, status: 'loading', sessions: [], failed: [] } })
    const { sessions, failed } = await fetchSessionsByIds(ids)
    if (get().idsRequestId !== idsRequestId) return []
    set({ idSearch: { ids, status: 'success', sessions, failed } })
    return failed
  },

  refreshIds: async () => {
    const { idSearch } = get()
    if (idSearch?.status === 'success') await get().searchIds(idSearch.ids)
  },

  clearIdSearch: () => set((state) => ({ idsRequestId: state.idsRequestId + 1, idSearch: null })),

  // Returns false when the page failed, so the page can say so. It pages only
  // a loaded first page, and a new fetchSessions or a reset drops its answer.
  fetchMore: async () => {
    const { filters, sessions, loadingMore, hasNextPage, status, requestId } = get()
    if (status !== 'success' || loadingMore || !canPage(hasNextPage, sessions.length)) return true
    set({ loadingMore: true })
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
          : {},
      )
      return true
    } catch {
      if (get().requestId !== requestId) return true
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
