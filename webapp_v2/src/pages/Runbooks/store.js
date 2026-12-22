import { create } from 'zustand'
import { useActivationStore } from '@/features/ActivationJourney/store'
import { aiSessionAnalyzerService } from '@/services/aiSessionAnalyzer'
import { connectionsService } from '@/services/connections'
import { runbooksService } from '@/services/runbooks'
import { useAuthStore } from '@/stores/useAuthStore'
import { showSnackbar } from '@/utils/snackbar'
import { metadataObject } from '@/features/RunWorkspace/helpers'
import { EXEC_HEADERS, execPayload, execSnackbar } from './helpers'

// Shared with the CLJS runner, so a role picked on one side opens on the other.
export const SELECTED_ROLE_KEY = 'runbooks-selected-connection'
// Written by the Web Terminal schema picker.
export const SELECTED_DATABASE_KEY = 'selected-database'

const messageOf = (err) => err?.response?.data?.message || err?.message

const readStorage = (key) => {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

const writeStorage = (key, value) => {
  try {
    if (value == null) localStorage.removeItem(key)
    else localStorage.setItem(key, value)
  } catch {
    // storage off: the choice lasts for this tab only
  }
}

const initial = {
  list: { status: 'idle', repositories: [], error: null, notConfigured: false },
  role: null,
  roleHasRule: false,
  runbook: null,
  search: '',
  exec: { status: 'idle', data: null, runbookName: null },
  metadataRows: [],
  metadataDraft: { key: '', value: '' },
  keepMetadata: false,
  calloutDismissed: false,
}

export const useRunbooksRunnerStore = create((set, get) => ({
  ...initial,
  listRequestId: 0,
  roleRequestId: 0,

  loadList: async () => {
    const requestId = get().listRequestId + 1
    const roleName = get().role?.name
    set((s) => ({ listRequestId: requestId, list: { ...s.list, status: 'loading', error: null, notConfigured: false } }))
    try {
      const { data } = await runbooksService.list(roleName)
      if (get().listRequestId !== requestId) return
      set({ list: { status: 'success', repositories: data?.repositories || [], error: null, notConfigured: false } })
      if (data?.errors?.length) {
        showSnackbar({ level: 'error', text: 'Failed to load runbooks', description: data.errors.join('\n') })
      }
    } catch (err) {
      if (get().listRequestId !== requestId) return
      // The gateway answers 404 when the organization has no runbooks configuration.
      const notConfigured = err?.response?.status === 404
      set({ list: { status: 'error', repositories: [], error: messageOf(err), notConfigured } })
      showSnackbar({ level: 'error', text: 'Failed to load runbooks', description: messageOf(err) })
    }
  },

  loadRoleRule: async (roleName) => {
    const requestId = get().roleRequestId
    set({ roleHasRule: false })
    if (!roleName) return
    try {
      const { data } = await aiSessionAnalyzerService.getConnectionRule(roleName)
      if (get().roleRequestId === requestId) set({ roleHasRule: Boolean(data) })
    } catch (err) {
      if (err?.response?.status === 404 || get().roleRequestId !== requestId) return
      showSnackbar({ level: 'error', text: 'Failed to load the AI Analyzer rule', description: messageOf(err) })
    }
  },

  init: async () => {
    const saved = readStorage(SELECTED_ROLE_KEY)
    const requestId = get().roleRequestId + 1
    set({ roleRequestId: requestId })
    if (!saved || saved === 'null' || saved.startsWith('{')) {
      if (saved?.startsWith('{')) writeStorage(SELECTED_ROLE_KEY, null)
      get().loadList()
      return
    }
    let role = null
    try {
      role = await connectionsService.getConnection(saved)
    } catch {
      role = null
    }
    if (get().roleRequestId !== requestId) return
    if (role && role.access_mode_runbooks !== 'disabled') {
      set({ role })
      get().loadList()
      get().loadRoleRule(role.name)
    } else {
      writeStorage(SELECTED_ROLE_KEY, null)
      set({ role: null })
      get().loadList()
    }
  },

  selectRole: (role) => {
    writeStorage(SELECTED_ROLE_KEY, role?.name ?? null)
    set((s) => ({ role, runbook: null, calloutDismissed: false, roleRequestId: s.roleRequestId + 1 }))
    get().loadList()
    get().loadRoleRule(role?.name)
  },

  clearExec: () => set({ exec: initial.exec }),
  openRunbook: (runbook) => set({ runbook }),
  closeRunbook: () => set({ runbook: null }),
  setSearch: (search) => set({ search }),
  dismissCallout: () => set({ calloutDismissed: true }),

  setMetadataRow: (index, field, value) =>
    set((s) => ({ metadataRows: s.metadataRows.map((r, i) => (i === index ? { ...r, [field]: value } : r)) })),
  setMetadataDraft: (field, value) => set((s) => ({ metadataDraft: { ...s.metadataDraft, [field]: value } })),
  addMetadata: () => {
    const { metadataDraft } = get()
    if (!metadataDraft.key || !metadataDraft.value) return
    set((s) => ({ metadataRows: [...s.metadataRows, metadataDraft], metadataDraft: { key: '', value: '' } }))
  },
  toggleKeepMetadata: () => set((s) => ({ keepMetadata: !s.keepMetadata })),

  takeMetadata: (extra = {}) => {
    const { metadataRows, metadataDraft, keepMetadata } = get()
    const extraRows = Object.entries(extra).map(([key, value]) => ({ key, value }))
    const metadata = metadataObject([...metadataRows, metadataDraft, ...extraRows])
    if (!keepMetadata) set({ metadataRows: [], metadataDraft: { key: '', value: '' } })
    return metadata
  },

  run: async ({ params, requiredMetadata, extra }) => {
    const { runbook, role } = get()
    if (!runbook || !role || get().exec.status === 'loading') return
    const metadata = get().takeMetadata(requiredMetadata)
    const payload = execPayload({
      runbook,
      connection: role,
      params,
      metadata,
      selectedDatabase: readStorage(SELECTED_DATABASE_KEY),
      extra,
    })
    set({ exec: { status: 'loading', data: null, runbookName: runbook.name } })
    try {
      const { data } = await runbooksService.exec(payload, { headers: EXEC_HEADERS })
      const snackbar = execSnackbar(data, runbook.name)
      if (snackbar) showSnackbar(snackbar)
      set({
        exec: {
          status: data?.output_status === 'running' ? 'running' : 'success',
          data: data || {},
          runbookName: runbook.name,
        },
      })
      window.dispatchEvent(new CustomEvent('hoop:session-executed'))
    } catch (err) {
      showSnackbar({ level: 'error', text: 'Failed to execute runbook', description: messageOf(err) })
      set({ exec: { status: 'failure', data: err?.response?.data || null, runbookName: runbook.name } })
    }
    useActivationStore.getState().advance()
  },

  reset: () =>
    set((s) => ({
      ...initial,
      listRequestId: s.listRequestId + 1,
      roleRequestId: s.roleRequestId + 1,
    })),
}))

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) useRunbooksRunnerStore.getState().reset()
})
