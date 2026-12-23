import { useRef, useState } from 'react'
import { isParallelActive, useParallelModeStore } from '@/features/ParallelMode'
import {
  EXEC_HEADERS,
  SELECTED_DATABASE_KEY,
  createRunGuard,
  envVarsFor,
  messageOf,
  readStorage,
  roleKind,
  runBlocked,
} from '@/features/RunWorkspace/helpers'
import { connectionsService } from '@/services/connections'
import { jiraTemplatesService } from '@/services/jiraTemplates'
import { sessionsService } from '@/services/sessions'
import { GATE_STATUS, useJiraPromptStore } from '@/stores/useJiraPromptStore'
import { useUserStore } from '@/stores/useUserStore'
import { showSnackbar } from '@/utils/snackbar'
import { needsJiraTemplate, scriptForDatabase } from './helpers'
import { useTerminalStore } from './store'

export const ANALYZE_BEFORE_FORMS_FLAG = 'experimental.analyze_before_run_forms'

const jiraIntegrationEnabled = async () => {
  const { data } = await jiraTemplatesService.getIntegration()
  return data?.status === 'enabled'
}

export const PLAN = { STOP: 'stop', METADATA: 'metadata', JIRA: 'jira', RUN: 'run' }

// One run on the selected role, as CLJS orders it: read the role again, analyze
// (flag on, forms ahead), then the required metadata, the Jira template, POST /sessions.
export async function planSingleRun(script) {
  const store = useTerminalStore.getState()
  if (!store.role) {
    showSnackbar({ level: 'error', text: 'Choose a resource role' })
    return { step: PLAN.STOP }
  }
  let role
  let jiraEnabled = false
  try {
    role = await connectionsService.getConnection(store.role.name)
    if (role && needsJiraTemplate(role)) jiraEnabled = await jiraIntegrationEnabled()
  } catch (err) {
    const missing = err?.response?.status === 404
    showSnackbar({ level: 'error', text: missing ? 'Resource role not found' : 'Failed to check the resource role. Try again.' })
    return { step: PLAN.STOP }
  }
  if (!role) {
    showSnackbar({ level: 'error', text: 'Resource role not found' })
    return { step: PLAN.STOP }
  }
  const selectedDatabase = readStorage(SELECTED_DATABASE_KEY)
  const request = {
    script: scriptForDatabase(roleKind(role), selectedDatabase, script),
    connection: role.name,
    envVars: envVarsFor(role, selectedDatabase),
  }
  const fields = role.mandatory_metadata_fields?.length ? role.mandatory_metadata_fields : null
  const needsJira = needsJiraTemplate(role) && jiraEnabled
  const analyzeFirst = Boolean(useUserStore.getState().featureFlags?.[ANALYZE_BEFORE_FORMS_FLAG])

  if ((fields || needsJira) && analyzeFirst) {
    const verdict = await store.analyze({ script: request.script, connection: role.name, metadata: store.metadata() })
    if (verdict !== 'forms') return { step: PLAN.STOP }
    // The verdict belongs to the analyzed role.
    if (useTerminalStore.getState().role?.name !== role.name) return { step: PLAN.STOP }
  }
  if (fields) return { step: PLAN.METADATA, request, fields, needsJira }
  if (needsJira) return { step: PLAN.JIRA, request }
  return { step: PLAN.RUN, request }
}

// A role picked while the run was planned, or a form was open, must not receive it.
export const requestRoleSelected = (request) => useTerminalStore.getState().role?.name === request.connection

export const terminalRunBlocked = ({ preparing, formOpen }) =>
  runBlocked({
    preparing,
    formOpen,
    execStatus: useTerminalStore.getState().exec.status,
    batchStatus: useParallelModeStore.getState().execution.status,
  })

export function useRunFlow() {
  const [metadataFields, setMetadataFields] = useState(null)
  const [jiraOpen, setJiraOpen] = useState(false)
  const [pending, setPending] = useState(null)
  const [dialog, setDialog] = useState(null)
  const [checking, setChecking] = useState(false)
  const [runGuard] = useState(() => createRunGuard(setChecking))
  const loadingTemplate = useJiraPromptStore((s) => s.templateFound && s.status === GATE_STATUS.LOADING)
  const [jiraLoading, setJiraLoading] = useState(false)
  const jiraLoad = useRef(0)

  const execute = (request, requiredMetadata = {}, extra) => {
    if (!requestRoleSelected(request)) {
      showSnackbar({ level: 'error', text: 'The resource role changed. Run the script again.' })
      return Promise.resolve()
    }
    const store = useTerminalStore.getState()
    const metadata = store.metadata(requiredMetadata)
    store.clearMetadataUnlessKept()
    return store.run({ ...request, metadata, extra })
  }

  const runParallel = async (script) => {
    const parallel = useParallelModeStore.getState()
    const batch = await parallel.prepare()
    if (!batch) return
    if (!batch.toExecute.length) {
      setDialog({
        title: 'Cannot Execute in Parallel Mode',
        text: 'All selected roles have restrictions (Jira Templates or Required Metadata) that prevent parallel execution.',
      })
      return
    }
    const store = useTerminalStore.getState()
    const metadata = store.metadata()
    store.clearMetadataUnlessKept()
    parallel.start({
      ...batch,
      send: (role, { batchId, signal }) =>
        sessionsService
          .create(
            {
              script,
              connection: role.name,
              metadata,
              env_vars: null,
              session_batch_id: batchId,
            },
            { signal, headers: EXEC_HEADERS },
          )
          .then((res) => res.data),
    })
  }

  const runWithJira = async (request, requiredMetadata) => {
    setPending({ request, requiredMetadata })
    const load = ++jiraLoad.current
    setJiraLoading(true)
    let result
    try {
      result = await useJiraPromptStore.getState().load(request.connection)
    } catch (err) {
      setJiraOpen(false)
      setPending(null)
      showSnackbar({ level: 'error', text: 'Failed to load the Jira template', description: messageOf(err) })
      return
    } finally {
      if (jiraLoad.current === load) setJiraLoading(false)
    }
    if (!result) return
    if (result.needed) {
      setJiraOpen(true)
      return
    }
    setJiraOpen(false)
    setPending(null)
    await execute(request, requiredMetadata, result.fields)
  }

  const runSingle = async (script) => {
    const plan = await planSingleRun(script)
    if (plan.step === PLAN.METADATA) {
      setPending({ request: plan.request, needsJira: plan.needsJira })
      setMetadataFields(plan.fields)
      return
    }
    if (plan.step === PLAN.JIRA) {
      await runWithJira(plan.request, {})
      return
    }
    if (plan.step === PLAN.RUN) await execute(plan.request)
  }

  const start = (script) => {
    if (terminalRunBlocked({ preparing: runGuard.isBusy(), formOpen: jiraOpen || metadataFields != null })) return
    if (isParallelActive(useParallelModeStore.getState())) {
      runGuard.run(() => runParallel(script))
      return
    }
    runGuard.run(() => runSingle(script))
  }

  return {
    start,
    checking,
    dialog,
    closeDialog: () => setDialog(null),
    metadata: {
      fields: metadataFields,
      onCancel: () => {
        setMetadataFields(null)
        setPending(null)
      },
      onSubmit: (values) => {
        const { request, needsJira } = pending
        setMetadataFields(null)
        if (needsJira) {
          runGuard.run(() => runWithJira(request, values))
          return
        }
        setPending(null)
        execute(request, values)
      },
    },
    jira: {
      opened: jiraOpen || (jiraLoading && loadingTemplate),
      onCancel: () => {
        jiraLoad.current += 1
        setJiraLoading(false)
        setJiraOpen(false)
        setPending(null)
        runGuard.release()
      },
      onSubmit: (fields) => {
        setJiraOpen(false)
        execute(pending.request, pending.requiredMetadata, fields)
        setPending(null)
      },
    },
  }
}
