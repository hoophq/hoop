import { create } from 'zustand'
import { sessionsService } from '@/services/sessions'
import { useAuthStore } from '@/stores/useAuthStore'
import { canPage, fetchSessionsByIds, readWindow } from '../fetch'

export const PAGE_SIZE = 20

const EMPTY = {
  // 'batch' (?batch_id, paged) | 'ids' (?id=a,b, one read per id) | null
  mode: null,
  batchId: null,
  ids: [],
  sessions: [],
  failed: [],
  hasNextPage: false,
  status: 'idle',
  error: null,
  loadingMore: false,
}

export const useFilteredSessionsStore = create((set, get) => ({
  ...EMPTY,
  requestId: 0,

  reset: () => set((state) => ({ ...EMPTY, requestId: state.requestId + 1 })),

  // ?batch_id wins over ?id, as in the legacy page.
  load: async ({ batchId, ids }) => {
    const requestId = get().requestId + 1
    const current = () => get().requestId === requestId
    if (batchId) {
      set({ ...EMPTY, requestId, mode: 'batch', batchId, status: 'loading' })
      try {
        const { data } = await sessionsService.list({ batch_id: batchId, limit: PAGE_SIZE, offset: 0, count: 'none' })
        if (current()) set({ sessions: data?.data ?? [], hasNextPage: Boolean(data?.has_next_page), status: 'success' })
      } catch (error) {
        if (current()) set({ status: 'error', error: error?.response?.data?.message ?? null })
      }
      return []
    }
    if (ids.length > 0) {
      set({ ...EMPTY, requestId, mode: 'ids', ids, status: 'loading' })
      const { sessions, failed } = await fetchSessionsByIds(ids)
      if (!current()) return []
      set({ sessions, failed, status: 'success' })
      return failed
    }
    set({ ...EMPTY, requestId, status: 'success' })
    return []
  },

  loadMore: async () => {
    const { mode, batchId, sessions, loadingMore, hasNextPage, status, requestId } = get()
    if (mode !== 'batch' || status !== 'success' || loadingMore || !canPage(hasNextPage, sessions.length)) return true
    set({ loadingMore: true })
    try {
      const { data } = await sessionsService.list({
        batch_id: batchId,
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

  refresh: async () => {
    const { mode, batchId, ids, sessions, status } = get()
    if (status !== 'success') return
    const requestId = get().requestId + 1
    set({ requestId, loadingMore: false })
    const current = () => get().requestId === requestId
    try {
      if (mode === 'batch') {
        const page = await readWindow({ batch_id: batchId }, Math.max(sessions.length, PAGE_SIZE))
        if (current()) set({ sessions: page.sessions, hasNextPage: page.hasNextPage })
      } else if (mode === 'ids') {
        const { sessions: rows, failed } = await fetchSessionsByIds(ids)
        if (current()) set({ sessions: rows, failed })
      }
    } catch {
      // The rows stay on screen.
    }
  },
}))

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) {
    useFilteredSessionsStore.getState().reset()
  }
})
