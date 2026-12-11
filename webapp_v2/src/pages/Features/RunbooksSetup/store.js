import { create } from 'zustand'
import { runbooksService } from '@/services/runbooks'
import { userGroupsService } from '@/services/userGroups'
import { useAuthStore } from '@/stores/useAuthStore'

const initialState = {
  rules: [],
  rulesStatus: 'idle', // 'idle' | 'loading' | 'success' | 'error'

  // null while the org has no configuration (the gateway answers 404).
  configuration: null,
  configurationStatus: 'idle',

  active: null,
  activeStatus: 'idle',

  runbookRepositories: [],
  runbookErrors: [],
  runbooksStatus: 'idle',

  groups: [],
  groupsStatus: 'idle',

  submitting: false,
}

const isNotFound = (error) => error?.response?.status === 404

export const useRunbooksSetupStore = create((set) => ({
  ...initialState,

  reset: () => set(initialState),

  fetchRules: async () => {
    set({ rulesStatus: 'loading' })
    try {
      const { data } = await runbooksService.listRules()
      set({ rules: data ?? [], rulesStatus: 'success' })
    } catch {
      set({ rulesStatus: 'error' })
    }
  },

  fetchConfiguration: async () => {
    set({ configurationStatus: 'loading' })
    try {
      const { data } = await runbooksService.getConfiguration()
      set({ configuration: data ?? null, configurationStatus: 'success' })
    } catch (error) {
      if (isNotFound(error)) {
        set({ configuration: null, configurationStatus: 'success' })
        return
      }
      set({ configurationStatus: 'error' })
    }
  },

  saveConfiguration: async (payload) => {
    set({ submitting: true })
    try {
      const { data } = await runbooksService.updateConfiguration(payload)
      set({ submitting: false, configuration: data })
      return { ok: true, configuration: data }
    } catch (error) {
      set({ submitting: false })
      return { ok: false, error }
    }
  },

  fetchRule: async (id) => {
    set({ active: null, activeStatus: 'loading' })
    try {
      const { data } = await runbooksService.getRule(id)
      set({ active: data, activeStatus: 'success' })
    } catch {
      set({ activeStatus: 'error' })
    }
  },

  clearActive: () => set({ active: null, activeStatus: 'idle' }),

  // A 404 means no repository is configured: the picker is empty, not broken.
  fetchRunbooks: async () => {
    set({ runbooksStatus: 'loading' })
    try {
      const { data } = await runbooksService.list()
      set({
        runbookRepositories: data?.repositories ?? [],
        runbookErrors: data?.errors ?? [],
        runbooksStatus: 'success',
      })
    } catch (error) {
      if (isNotFound(error)) {
        set({ runbookRepositories: [], runbookErrors: [], runbooksStatus: 'success' })
        return
      }
      set({ runbookRepositories: [], runbookErrors: [], runbooksStatus: 'error' })
    }
  },

  fetchGroups: async () => {
    set({ groupsStatus: 'loading' })
    try {
      const { data } = await userGroupsService.list()
      set({ groups: data ?? [], groupsStatus: 'success' })
    } catch {
      set({ groups: [], groupsStatus: 'error' })
    }
  },

  createRule: async (payload) => {
    set({ submitting: true })
    try {
      await runbooksService.createRule(payload)
      set({ submitting: false })
      return { ok: true }
    } catch (error) {
      set({ submitting: false })
      return { ok: false, error }
    }
  },

  updateRule: async (id, payload) => {
    set({ submitting: true })
    try {
      await runbooksService.updateRule(id, payload)
      set({ submitting: false })
      return { ok: true }
    } catch (error) {
      set({ submitting: false })
      return { ok: false, error }
    }
  },

  deleteRule: async (id) => {
    set({ submitting: true })
    try {
      await runbooksService.deleteRule(id)
      set((state) => ({
        submitting: false,
        rules: state.rules.filter((rule) => rule.id !== id),
      }))
      return { ok: true }
    } catch (error) {
      set({ submitting: false })
      return { ok: false, error }
    }
  },
}))

// The configuration holds Git secrets: drop it with the session.
useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) {
    useRunbooksSetupStore.getState().reset()
  }
})
