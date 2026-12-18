import { useRef, useState } from 'react'
import { isParallelActive, useParallelModeStore } from '@/features/ParallelMode'
import { runbooksService } from '@/services/runbooks'
import { GATE_STATUS, useJiraPromptStore } from '@/stores/useJiraPromptStore'
import { showSnackbar } from '@/utils/snackbar'
import { createRunGuard } from '@/features/RunWorkspace/helpers'
import { EXEC_HEADERS, execPayload } from './helpers'
import { SELECTED_DATABASE_KEY, useRunbooksRunnerStore } from './store'

const readSelectedDatabase = () => {
  try {
    return localStorage.getItem(SELECTED_DATABASE_KEY)
  } catch {
    return null
  }
}

export function useRunFlow() {
  const [metadataFields, setMetadataFields] = useState(null)
  const [jiraOpen, setJiraOpen] = useState(false)
  const [pending, setPending] = useState(null)
  const [dialog, setDialog] = useState(null)
  const [checking, setChecking] = useState(false)
  const [runGuard] = useState(() => createRunGuard(setChecking))
  const loadingTemplate = useJiraPromptStore((s) => s.templateFound && s.status === GATE_STATUS.LOADING)
  // This flow's own template load; a cancelled one stops counting at once.
  const [jiraLoading, setJiraLoading] = useState(false)
  const jiraLoad = useRef(0)
  const guard = runGuard.run

  const runParallel = async (params) => {
    const runner = useRunbooksRunnerStore.getState()
    const parallel = useParallelModeStore.getState()
    const { runbook } = runner
    const batch = await parallel.prepare()
    if (!batch) return
    if (!batch.toExecute.length) {
      setDialog({
        title: 'Cannot Execute in Parallel Mode',
        text: 'All selected roles have restrictions (Jira Templates or Required Metadata) that prevent parallel execution.',
      })
      return
    }
    const metadata = runner.takeMetadata()
    const selectedDatabase = readSelectedDatabase()
    parallel.start({
      ...batch,
      send: (role, { batchId, signal }) =>
        runbooksService
          .exec(execPayload({ runbook, connection: role, params, metadata, selectedDatabase, batchId }), {
            signal,
            headers: EXEC_HEADERS,
          })
          .then((res) => res.data),
    })
  }

  const runWithJira = async (params, requiredMetadata) => {
    const role = useRunbooksRunnerStore.getState().role
    setPending({ params, requiredMetadata })
    const load = ++jiraLoad.current
    setJiraLoading(true)
    let result
    try {
      result = await useJiraPromptStore.getState().load(role.name)
    } catch (err) {
      setJiraOpen(false)
      setPending(null)
      showSnackbar({
        level: 'error',
        text: 'Failed to load the Jira template',
        description: err?.response?.data?.message || err?.message,
      })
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
    useRunbooksRunnerStore.getState().run({ params, requiredMetadata, extra: result.fields })
  }

  const start = (params) => {
    if (runGuard.isBusy()) return
    if (isParallelActive(useParallelModeStore.getState())) {
      guard(() => runParallel(params))
      return
    }
    const role = useRunbooksRunnerStore.getState().role
    if (!role || role.access_mode_runbooks !== 'enabled') {
      setDialog({
        title: 'Runbooks access mode is disabled',
        text: 'This resource role does not allow Runbooks. Enable it in the resource role settings.',
      })
      return
    }
    if (role.mandatory_metadata_fields?.length) {
      setPending({ params })
      setMetadataFields(role.mandatory_metadata_fields)
      return
    }
    guard(() => runWithJira(params, {}))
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
        setMetadataFields(null)
        guard(() => runWithJira(pending.params, values))
      },
    },
    jira: {
      // While this flow loads a found template, the gate shows its loading modal, as in CLJS.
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
        useRunbooksRunnerStore.getState().run({ ...pending, extra: fields })
        setPending(null)
      },
    },
  }
}
