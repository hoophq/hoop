import { useState } from 'react'
import { isParallelActive, useParallelModeStore } from '@/features/ParallelMode'
import { runbooksService } from '@/services/runbooks'
import { useJiraPromptStore } from '@/stores/useJiraPromptStore'
import { showSnackbar } from '@/utils/snackbar'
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

  const runParallel = async (params) => {
    const runner = useRunbooksRunnerStore.getState()
    const parallel = useParallelModeStore.getState()
    const { runbook } = runner
    const batch = await parallel.prepare()
    if (!batch) return
    if (!batch.toExecute.length) {
      setDialog({
        title: 'Cannot run in Parallel Mode',
        text: 'Every selected resource role has a Jira Template or required metadata, which Parallel Mode cannot ask for.',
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
    let result
    try {
      result = await useJiraPromptStore.getState().load(role.name)
    } catch (err) {
      showSnackbar({
        level: 'error',
        text: 'Failed to load the Jira template',
        description: err?.response?.data?.message || err?.message,
      })
      return
    }
    if (!result) return
    if (result.needed) {
      setPending({ params, requiredMetadata })
      setJiraOpen(true)
      return
    }
    useRunbooksRunnerStore.getState().run({ params, requiredMetadata, extra: result.fields })
  }

  const start = (params) => {
    if (isParallelActive(useParallelModeStore.getState())) {
      runParallel(params)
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
    runWithJira(params, {})
  }

  return {
    start,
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
        runWithJira(pending.params, values)
      },
    },
    jira: {
      opened: jiraOpen,
      onCancel: () => {
        setJiraOpen(false)
        setPending(null)
      },
      onSubmit: (fields) => {
        setJiraOpen(false)
        useRunbooksRunnerStore.getState().run({ ...pending, extra: fields })
        setPending(null)
      },
    },
  }
}
