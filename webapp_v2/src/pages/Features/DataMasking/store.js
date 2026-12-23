import { create } from 'zustand'
import { dataMaskingService } from '@/services/dataMasking'
import { attributesService } from '@/services/attributes'

let listRequestId = 0

export const useDataMaskingStore = create((set) => ({
  list: [],
  listStatus: 'idle', // 'idle' | 'loading' | 'success' | 'error'

  active: null,
  activeStatus: 'idle',

  attributes: [],
  attributesStatus: 'idle',

  submitting: false,

  fetchList: async () => {
    const requestId = ++listRequestId
    set({ listStatus: 'loading' })
    try {
      const { data } = await dataMaskingService.list()
      // Only the newest request commits: an older answer must not replace a newer list.
      if (requestId === listRequestId) set({ list: data ?? [], listStatus: 'success' })
    } catch {
      if (requestId === listRequestId) set({ listStatus: 'error' })
    }
  },

  fetchActive: async (id) => {
    set({ active: null, activeStatus: 'loading' })
    try {
      const { data } = await dataMaskingService.get(id)
      set({ active: data, activeStatus: 'success' })
    } catch {
      set({ activeStatus: 'error' })
    }
  },

  clearActive: () => set({ active: null, activeStatus: 'idle' }),

  fetchAttributes: async () => {
    set({ attributesStatus: 'loading' })
    try {
      // /attributes returns a wrapper: { data: [...] }.
      const { data } = await attributesService.list()
      set({ attributes: data?.data ?? [], attributesStatus: 'success' })
    } catch {
      set({ attributesStatus: 'error' })
    }
  },

  createRule: async (payload) => {
    set({ submitting: true })
    try {
      await dataMaskingService.create(payload)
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
      await dataMaskingService.update(id, payload)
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
      await dataMaskingService.remove(id)
      set((state) => ({
        submitting: false,
        list: state.list.filter((r) => r.id !== id),
      }))
      return { ok: true }
    } catch (error) {
      set({ submitting: false })
      return { ok: false, error }
    }
  },
}))
