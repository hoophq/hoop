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

export const useRunbooksSetupStore = create((set, get) => {
  // Commits only while the session that sent the request is current, so an
  // answer that arrives after the logout reset is dropped.
  const inSession = () => {
    const { session } = get()
    return (patch) =>
      set((state) => {
        if (state.session !== session) return {}
        return typeof patch === 'function' ? patch(state) : patch
      })
  }

  // The PUT replaces the whole repository list. A GET waits for the PUT in
  // flight, and a successful PUT drops older GETs, so no form starts from
  // the list a save replaced.
  let pendingSave = null

  return {
    ...initialState,
    session: 0,
    // Bumped by every fetchRule, clearActive and reset: a late answer for
    // another rule cannot fill the edit form.
    activeRequestId: 0,
    configurationRequestId: 0,

    reset: () =>
      set((state) => ({
        ...initialState,
        session: state.session + 1,
        activeRequestId: state.activeRequestId + 1,
        configurationRequestId: state.configurationRequestId + 1,
      })),

    fetchRules: async () => {
      const commit = inSession()
      set({ rulesStatus: 'loading' })
      try {
        const { data } = await runbooksService.listRules()
        commit({ rules: data ?? [], rulesStatus: 'success' })
      } catch {
        commit({ rulesStatus: 'error' })
      }
    },

    fetchConfiguration: async () => {
      const commitInSession = inSession()
      set({ configurationStatus: 'loading' })
      if (pendingSave) await pendingSave
      const requestId = get().configurationRequestId + 1
      set({ configurationRequestId: requestId })
      const commit = (patch) =>
        commitInSession((state) => (state.configurationRequestId === requestId ? patch : {}))
      try {
        const { data } = await runbooksService.getConfiguration()
        commit({ configuration: data ?? null, configurationStatus: 'success' })
      } catch (error) {
        if (isNotFound(error)) {
          commit({ configuration: null, configurationStatus: 'success' })
          return
        }
        commit({ configurationStatus: 'error' })
      }
    },

    saveConfiguration: async (payload) => {
      const commit = inSession()
      set({ submitting: true })
      const request = runbooksService.updateConfiguration(payload)
      const settled = request.then(
        () => {},
        () => {},
      )
      pendingSave = settled
      try {
        const { data } = await request
        commit((state) => ({
          submitting: false,
          configuration: data,
          configurationStatus: 'success',
          configurationRequestId: state.configurationRequestId + 1,
        }))
        return { ok: true, configuration: data }
      } catch (error) {
        commit({ submitting: false })
        return { ok: false, error }
      } finally {
        if (pendingSave === settled) pendingSave = null
      }
    },

    fetchRule: async (id) => {
      const requestId = get().activeRequestId + 1
      set({ activeRequestId: requestId, active: null, activeStatus: 'loading' })
      const commit = (patch) => set((state) => (state.activeRequestId === requestId ? patch : {}))
      try {
        const { data } = await runbooksService.getRule(id)
        commit({ active: data, activeStatus: 'success' })
      } catch {
        commit({ activeStatus: 'error' })
      }
    },

    clearActive: () =>
      set((state) => ({ active: null, activeStatus: 'idle', activeRequestId: state.activeRequestId + 1 })),

    // A 404 means no repository is configured: the picker is empty, not broken.
    fetchRunbooks: async () => {
      const commit = inSession()
      set({ runbooksStatus: 'loading' })
      try {
        const { data } = await runbooksService.list()
        commit({
          runbookRepositories: data?.repositories ?? [],
          runbookErrors: data?.errors ?? [],
          runbooksStatus: 'success',
        })
      } catch (error) {
        if (isNotFound(error)) {
          commit({ runbookRepositories: [], runbookErrors: [], runbooksStatus: 'success' })
          return
        }
        commit({ runbookRepositories: [], runbookErrors: [], runbooksStatus: 'error' })
      }
    },

    fetchGroups: async () => {
      const commit = inSession()
      set({ groupsStatus: 'loading' })
      try {
        const { data } = await userGroupsService.list()
        commit({ groups: data ?? [], groupsStatus: 'success' })
      } catch {
        commit({ groups: [], groupsStatus: 'error' })
      }
    },

    createRule: async (payload) => {
      const commit = inSession()
      set({ submitting: true })
      try {
        await runbooksService.createRule(payload)
        commit({ submitting: false })
        return { ok: true }
      } catch (error) {
        commit({ submitting: false })
        return { ok: false, error }
      }
    },

    updateRule: async (id, payload) => {
      const commit = inSession()
      set({ submitting: true })
      try {
        await runbooksService.updateRule(id, payload)
        commit({ submitting: false })
        return { ok: true }
      } catch (error) {
        commit({ submitting: false })
        return { ok: false, error }
      }
    },

    deleteRule: async (id) => {
      const commit = inSession()
      set({ submitting: true })
      try {
        await runbooksService.deleteRule(id)
        commit((state) => ({
          submitting: false,
          rules: state.rules.filter((rule) => rule.id !== id),
        }))
        return { ok: true }
      } catch (error) {
        commit({ submitting: false })
        return { ok: false, error }
      }
    },
  }
})

// The configuration holds Git secrets: drop it with the session.
useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) {
    useRunbooksSetupStore.getState().reset()
  }
})
