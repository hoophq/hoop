import { create } from 'zustand'
import { useAuthStore } from '@/stores/useAuthStore'
import { fetchActivationLists } from './lists'

// Shared with the CLJS terminal banner.
export const BANNER_SEEN_KEY = 'activation-journey-terminal-banner-seen'

const readSeen = () => {
  try {
    return Boolean(localStorage.getItem(BANNER_SEEN_KEY))
  } catch {
    return false
  }
}

const initial = () => ({
  ready: false,
  lists: { guardrails: [], masking: [], 'ai-analyzer': [] },
  providerOk: false,
  index: 0,
  dismissed: false,
})

let requestId = 0

export const useActivationStore = create((set) => ({
  ...initial(),

  load: async () => {
    const current = ++requestId
    set({ dismissed: readSeen() })
    const result = await fetchActivationLists()
    if (current !== requestId) return
    set({ ...result, ready: true })
  },

  // One step per run, so the banner shows the next feature.
  advance: () => set((s) => ({ index: s.index + 1 })),

  dismiss: () => {
    try {
      localStorage.setItem(BANNER_SEEN_KEY, 'true')
    } catch {
      // storage off: dismissed for this page only
    }
    set({ dismissed: true })
  },

  reset: () => {
    requestId++
    set(initial())
  },
}))

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) useActivationStore.getState().reset()
})
