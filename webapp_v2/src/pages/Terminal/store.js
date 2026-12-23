import { create } from 'zustand'
import { useActivationStore } from '@/features/ActivationJourney/store'
import { EXEC_HEADERS, messageOf, metadataObject, readStorage, writeStorage } from '@/features/RunWorkspace/helpers'
import { DEMO_NAME, DEMO_QUERY, demoConnection } from '@/pages/Onboarding/onboarding'
import { agentsService } from '@/services/agents'
import { aiSessionAnalyzerService } from '@/services/aiSessionAnalyzer'
import { connectionsService } from '@/services/connections'
import { federationService } from '@/services/federation'
import { jiraTemplatesService } from '@/services/jiraTemplates'
import { protectionProfilesService } from '@/services/protectionProfiles'
import { sessionsService } from '@/services/sessions'
import { useAuthStore } from '@/stores/useAuthStore'
import { showSnackbar } from '@/utils/snackbar'
import { SELECTED_CONNECTION_KEY, execSnackbar, roleNameFromEdn, roleNameToEdn, writeDraft } from './helpers'
import { useTerminalSchemaStore } from './schemaStore'

const initial = {
  role: null,
  roleHasRule: false,
  oauthStatus: null,
  language: null,
  exec: { status: 'idle', data: null },
  metadataRows: [],
  metadataDraft: { key: '', value: '' },
  keepMetadata: false,
  calloutDismissed: false,
  jiraEnabled: false,
  // Whether the user can see any resource role: none shows the quickstart.
  roles: { status: 'idle', empty: false },
}

const sessionExecuted = () => window.dispatchEvent(new CustomEvent('hoop:session-executed'))

// A result lands only while its run is the latest: a clear on return to the page drops a run still in flight.
let execSeq = 0

export const useTerminalStore = create((set, get) => ({
  ...initial,
  roleRequestId: 0,

  loadRoles: async () => {
    set((s) => (s.roles.status === 'idle' ? { roles: { ...s.roles, status: 'loading' } } : {}))
    try {
      const { data } = await connectionsService.list({ page: 1, page_size: 1 })
      set({ roles: { status: 'success', empty: !(data?.data?.length > 0) } })
    } catch (err) {
      set({ roles: { status: 'error', empty: false } })
      showSnackbar({ level: 'error', text: 'Failed to load resource roles', description: messageOf(err) })
    }
  },

  loadRoleRule: async (roleName, requestId) => {
    try {
      const { data } = await aiSessionAnalyzerService.getConnectionRule(roleName)
      if (get().roleRequestId === requestId) set({ roleHasRule: Boolean(data) })
    } catch (err) {
      if (err?.response?.status === 404 || get().roleRequestId !== requestId) return
      showSnackbar({ level: 'error', text: 'Failed to load the AI Analyzer rule', description: messageOf(err) })
    }
  },

  // A 404 means the role is not federated for this user: nothing to connect.
  loadOAuthStatus: async (roleName) => {
    try {
      const { data } = await federationService.oauthStatus(roleName)
      if (get().role?.name === roleName) set({ oauthStatus: data || null })
    } catch {
      if (get().role?.name === roleName) set({ oauthStatus: null })
    }
  },

  // Reads the role again: only the detail carries effective_features.
  openRole: async (name, { persist = true } = {}) => {
    const requestId = get().roleRequestId + 1
    set({ roleRequestId: requestId, roleHasRule: false, oauthStatus: null })
    let role = null
    let error = null
    try {
      role = await connectionsService.getConnection(name)
    } catch (err) {
      error = err
    }
    if (get().roleRequestId !== requestId) return
    if (error) showSnackbar({ level: 'error', text: 'Failed to load the resource role', description: messageOf(error) })
    if (!role || role.access_mode_exec === 'disabled') {
      // A role from the URL that cannot run leaves the saved one alone.
      if (roleNameFromEdn(readStorage(SELECTED_CONNECTION_KEY)) === name) writeStorage(SELECTED_CONNECTION_KEY, null)
      set({ role: null, calloutDismissed: false })
      return
    }
    if (persist) writeStorage(SELECTED_CONNECTION_KEY, roleNameToEdn(role.name))
    set({ role })
    get().loadRoleRule(role.name, requestId)
    if (role.subtype === 'bigquery') get().loadOAuthStatus(role.name)
  },

  init: (urlRole) => {
    const name = urlRole || roleNameFromEdn(readStorage(SELECTED_CONNECTION_KEY))
    return name ? get().openRole(name, { persist: Boolean(urlRole) }) : Promise.resolve()
  },

  // The requirements callout names a Jira template only while the integration is on.
  loadJiraIntegration: async () => {
    try {
      const { data } = await jiraTemplatesService.getIntegration()
      set({ jiraEnabled: data?.status === 'enabled' })
    } catch {
      set({ jiraEnabled: false })
    }
  },

  // Another role from the URL: the same reset as a pick in the dialog.
  switchRole: (name) => {
    useTerminalSchemaStore.getState().clear()
    set({ language: null, calloutDismissed: false })
    return get().openRole(name)
  },

  // A role picked in the dialog: a new role starts with its own language and database.
  selectRole: (row) => {
    useTerminalSchemaStore.getState().clear()
    writeStorage(SELECTED_CONNECTION_KEY, roleNameToEdn(row.name))
    set({ role: row, language: null, calloutDismissed: false })
    return get().openRole(row.name)
  },

  setLanguage: (language) => set({ language }),
  clearExec: () => {
    execSeq += 1
    set({ exec: initial.exec })
  },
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

  metadata: (extra = {}) => {
    const { metadataRows, metadataDraft } = get()
    const extraRows = Object.entries(extra).map(([key, value]) => ({ key, value }))
    return metadataObject([...metadataRows, metadataDraft, ...extraRows])
  },
  clearMetadataUnlessKept: () => {
    if (!get().keepMetadata) set({ metadataRows: [], metadataDraft: { key: '', value: '' } })
  },

  // Resolves to 'blocked', 'forms' (open the forms), 'error' or 'stale' (the output was cleared meanwhile).
  analyze: async ({ script, connection, metadata }) => {
    const previous = get().exec
    const id = ++execSeq
    set({ exec: { status: 'loading', data: null } })
    try {
      const res = await sessionsService.analyze({ script, connection, metadata }, { headers: EXEC_HEADERS })
      if (id !== execSeq) return 'stale'
      if (res.status === 200 && res.data) {
        set({ exec: { status: 'success', data: { ...res.data, script } } })
        sessionExecuted()
        useActivationStore.getState().advance()
        return 'blocked'
      }
      set({ exec: previous })
      return 'forms'
    } catch (err) {
      if (id !== execSeq) return 'stale'
      if (err?.response?.status === 412) {
        set({ exec: previous })
        return 'forms'
      }
      showSnackbar({ level: 'error', text: 'Failed to analyze script', description: messageOf(err) })
      set({ exec: { status: 'failure', data: err?.response?.data || { message: messageOf(err) } } })
      useActivationStore.getState().advance()
      return 'error'
    }
  },

  run: async ({ script, connection, metadata, envVars, extra }) => {
    const id = ++execSeq
    set({ exec: { status: 'loading', data: null } })
    try {
      const { data } = await sessionsService.create(
        { script, connection, metadata, env_vars: envVars, ...(extra || {}) },
        { headers: EXEC_HEADERS },
      )
      if (id === execSeq) {
        const snackbar = execSnackbar(data)
        if (snackbar) showSnackbar(snackbar)
        set({
          exec: { status: data?.output_status === 'running' ? 'running' : 'success', data: { ...(data || {}), script } },
        })
        sessionExecuted()
      }
    } catch (err) {
      if (id === execSeq) {
        showSnackbar({ level: 'error', text: 'Failed to execute script', description: messageOf(err) })
        set({ exec: { status: 'failure', data: err?.response?.data || { message: messageOf(err) } } })
      }
    }
    useActivationStore.getState().advance()
  },

  // The quickstart: a demo Postgres on the first agent, opened with a sample query.
  // Resolves to 'created', 'no-agent' or 'error'.
  createDemo: async () => {
    try {
      const { data: agents } = await agentsService.list()
      if (!agents?.length) return 'no-agent'
      const { attribute_name: profileAttribute } = (await protectionProfilesService.get()) || {}
      await connectionsService.create(demoConnection({ agentId: agents[0].id, profileAttribute }))
    } catch (err) {
      showSnackbar({ level: 'error', text: 'Failed to create the demo Resource', description: messageOf(err) })
      return 'error'
    }
    writeDraft(DEMO_QUERY)
    showSnackbar({ level: 'success', text: 'Demo Resource created.' })
    useTerminalSchemaStore.getState().clear()
    // The workspace mounts next and opens the saved role.
    writeStorage(SELECTED_CONNECTION_KEY, roleNameToEdn(DEMO_NAME))
    set({ role: null, language: null, roles: { status: 'success', empty: false } })
    return 'created'
  },

  reset: () => {
    execSeq += 1
    set((s) => ({ ...initial, roleRequestId: s.roleRequestId + 1 }))
  },
}))

useAuthStore.subscribe((state, prev) => {
  if (prev.isAuthenticated && !state.isAuthenticated) useTerminalStore.getState().reset()
})
