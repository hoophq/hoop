import { create } from 'zustand'
import { authConfigService } from '@/services/authConfig'
import { useAuthStore } from '@/stores/useAuthStore'
import { showSnackbar } from '@/utils/snackbar'
import { buildAuthPayload, fromApi, selectClientAuth, selectProvider } from './authConfig'

const errorMessage = (err) => err?.response?.data?.message ?? err?.message ?? null

const initial = { status: 'idle', error: null, form: null, saving: false, generating: false }

let loadId = 0
let keysMinted = 0

export const useAuthConfigStore = create((set, get) => {
  const edit = (fn) => set((s) => (s.form ? { form: fn(s.form) } : {}))

  return {
    ...initial,

    // Every visit reads the gateway again, so an edit left unsaved is not shown as saved.
    // A key generated in an earlier visit stays while the gateway still holds it as pending.
    // `silent` keeps the form on screen while it refreshes after a save.
    load: async ({ silent = false } = {}) => {
      const id = ++loadId
      const minted = keysMinted
      if (!silent) set({ status: 'loading', error: null })
      try {
        const { data } = await authConfigService.get()
        if (id !== loadId) return
        const form = fromApi(data)
        const unsaved = get().form?.apiKey
        // A key minted after this read started cannot be in its response.
        const pending = unsaved?.secret === data.rollout_api_key || keysMinted !== minted
        if (unsaved?.newlyGenerated && pending) form.apiKey = unsaved
        set({ status: 'ready', error: null, form })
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
      if (get().saving || get().generating) return
      set({ generating: true })
      try {
        const { data } = await authConfigService.generateApiKey()
        keysMinted += 1
        set({ generating: false })
        edit((f) => ({ ...f, apiKey: { secret: data.rollout_api_key, newlyGenerated: true } }))
        showSnackbar({ level: 'success', text: 'New API key generated. Save to apply it.' })
      } catch (err) {
        set({ generating: false })
        showSnackbar({ level: 'error', text: 'Failed to generate a new API key.', description: errorMessage(err) })
      }
    },

    save: async () => {
      const { form, saving, generating } = get()
      if (!form || saving || generating) return
      set({ saving: true })
      try {
        await authConfigService.update(buildAuthPayload(form))
        edit((f) =>
          f.apiKey.secret === form.apiKey.secret ? { ...f, apiKey: { ...f.apiKey, newlyGenerated: false } } : f,
        )
        showSnackbar({ level: 'success', text: 'Authentication configuration saved.' })
        // Still saving until the reload lands, so a second confirm cannot send the key again.
        await get().load({ silent: true })
        set({ saving: false })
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
