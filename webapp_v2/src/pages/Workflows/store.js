import { create } from 'zustand'
import { sessionsService } from '@/services/sessions'
import { useAuthStore } from '@/stores/useAuthStore'
import { MAX_PAGE_SIZE, eachLimited } from '@/pages/Sessions/fetch'
import { DETAIL_CONCURRENCY, WORKFLOW_CAP, sortByStart } from './helpers'

const EMPTY = {
  correlationId: null,
  status: 'idle',
  error: null,
  sessions: [],
  total: 0,
  firstStartedAt: null,
  details: {},
  expanded: [],
}

async function readFirstStart(correlationId, total) {
  try {
    const { data } = await sessionsService.list({
      correlation_id: correlationId,
      limit: 1,
      offset: total - 1,
      count: 'none',
    })
    return data?.data?.[0]?.start_date ?? null
  } catch {
    return null
  }
}

export const useWorkflowStore = create((set, get) => ({
  ...EMPTY,
  requestId: 0,

  reset: () => set((state) => ({ ...EMPTY, requestId: state.requestId + 1 })),

  setExpanded: (expanded) => set({ expanded }),

  // `keep`: no loader, the open steps stay open, a failure keeps the rows.
  load: async (correlationId, { keep = false } = {}) => {
    const requestId = get().requestId + 1
    const current = () => get().requestId === requestId
    if (keep) set({ requestId })
    else set({ ...EMPTY, requestId, correlationId, status: 'loading' })
    try {
      // count=exact: the page says "first 200 of N" from `total`.
      const { data: first } = await sessionsService.list({
        correlation_id: correlationId,
        limit: MAX_PAGE_SIZE,
        offset: 0,
        count: 'exact',
      })
      let rows = first?.data ?? []
      if (first?.has_next_page && rows.length < WORKFLOW_CAP) {
        const { data: next } = await sessionsService.list({
          correlation_id: correlationId,
          limit: Math.min(MAX_PAGE_SIZE, WORKFLOW_CAP - rows.length),
          offset: rows.length,
          count: 'none',
        })
        rows = rows.concat(next?.data ?? [])
      }
      const total = Math.max(Number(first?.total) || 0, Math.min(rows.length, WORKFLOW_CAP))
      // The list is newest first: past the cap, the first step is the last row.
      const firstStartedAt = total > WORKFLOW_CAP ? await readFirstStart(correlationId, total) : null
      if (!current()) return
      const sessions = sortByStart(rows.slice(0, WORKFLOW_CAP))
      const ids = sessions.map((s) => s.id)
      const before = new Set(get().sessions.map((s) => s.id))
      const expanded = keep
        ? ids.filter((id) => get().expanded.includes(id) || !before.has(id))
        : ids
      set({
        status: 'ready',
        error: null,
        sessions,
        total,
        firstStartedAt,
        expanded,
        details: keep ? get().details : Object.fromEntries(ids.map((id) => [id, { status: 'loading' }])),
      })
      get().loadDetails(ids, requestId)
    } catch (error) {
      if (current() && !keep) set({ status: 'error', error: error?.response?.data?.message ?? null })
    }
  },

  loadDetails: async (ids, requestId) => {
    const current = () => get().requestId === requestId
    const put = (id, detail) => set((state) => ({ details: { ...state.details, [id]: detail } }))
    await eachLimited(ids, DETAIL_CONCURRENCY, async (id) => {
      if (!current()) return
      try {
        const { data } = await sessionsService.get(id, { expand: 'session_input' })
        if (current()) put(id, { status: 'ready', data })
      } catch {
        if (current()) put(id, { status: 'error' })
      }
    })
  },
}))

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) {
    useWorkflowStore.getState().reset()
  }
})
