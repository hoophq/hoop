import { create } from 'zustand'
import { authConfigService } from '@/services/authConfig'
import { useAuthStore } from '@/stores/useAuthStore'
import { showSnackbar } from '@/utils/snackbar'
import { buildAuthPayload, fromApi, selectClientAuth, selectProvider } from './authConfig'

const errorMessage = (err) => err?.response?.data?.message ?? err?.message ?? null

const initial = { status: 'idle', error: null, form: null, saving: false, generating: false }

let loadId = 0

export const useAuthConfigStore = create((set, get) => {
  const edit = (fn) => set((s) => (s.form ? { form: fn(s.form) } : {}))

  return {
    ...initial,

    // Every visit reads the gateway again, so an edit left unsaved is not shown as saved.
    // `silent` keeps the form on screen while it refreshes after a save.
    load: async ({ silent = false } = {}) => {
      const id = ++loadId
      if (!silent) set({ status: 'loading', error: null })
      try {
        const { data } = await authConfigService.get()
        if (id === loadId) set({ status: 'ready', error: null, form: fromApi(data) })
      } catch (err) {
        if (id === loadId && !silent) set({ status: 'error', error: errorMessage(err) })
      }
    },

    setAuthMethod: (authMethod) => edit((f) => ({ ...f, authMethod })),
    setProtocol: (protocol) => edit((f) => ({ ...f, protocol })),
    setProvider: (provider) => edit((f) => selectProvider(f, provider)),
    setClientAuth: (clientAuth) => edit((f) => selectClientAuth(f, clientAuth)),
    setOidcField: (field, value) =>
      edit((f) => ({
        ...f,
        oidc: { ...f.oidc, [field]: value, ...(field === 'scopes' ? { scopesAutoSeeded: false } : {}) },
      })),
    setSamlField: (field, value) => edit((f) => ({ ...f, saml: { ...f.saml, [field]: value } })),
    setField: (field, value) => edit((f) => ({ ...f, [field]: value })),

    // The minted key stays in the form until a save carries it.
    generateApiKey: async () => {
      set({ generating: true })
      try {
        const { data } = await authConfigService.generateApiKey()
        set({ generating: false })
        edit((f) => ({ ...f, apiKey: { secret: data.rollout_api_key, newlyGenerated: true } }))
        showSnackbar({ level: 'success', text: 'New API key generated. Save to apply it.' })
      } catch (err) {
        set({ generating: false })
        showSnackbar({ level: 'error', text: 'Failed to generate a new API key.', description: errorMessage(err) })
      }
    },

    save: async () => {
      const { form } = get()
      if (!form) return
      set({ saving: true })
      try {
        await authConfigService.update(buildAuthPayload(form))
        set({ saving: false })
        showSnackbar({ level: 'success', text: 'Authentication configuration saved.' })
        await get().load({ silent: true })
      } catch (err) {
        set({ saving: false })
        showSnackbar({
          level: 'error',
          text: 'Failed to save the authentication configuration.',
          description: errorMessage(err),
        })
      }
    },

    reset: () => {
      loadId += 1
      set(initial)
    },
  }
})

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) useAuthConfigStore.getState().reset()
})
