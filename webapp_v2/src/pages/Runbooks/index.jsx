import { useEffect, useLayoutEffect, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Box, Group, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import DarkScope from '@/components/DarkScope'
import Modal from '@/components/Modal'
import JiraPromptGate from '@/features/JiraPromptGate'
import {
  ExecutionSummary,
  SelectionModal,
  isParallelActive,
  useParallelModeStore,
} from '@/features/ParallelMode'
import {
  AnalyzerBlocked,
  AnalyzerThinking,
  CalloutStack,
  MetadataPanel,
  OTHER_MIN,
  OutputPanel,
  RequiredMetadataModal,
  RequirementsCallout,
  RolePicker,
  usePaneSize,
} from '@/features/RunWorkspace'
import { roleKind } from '@/features/RunWorkspace/helpers'
import classes from '@/features/RunWorkspace/RunWorkspace.module.css'
import { useDarkMode } from '@/features/RunWorkspace/useDarkMode'
import FullBleed from '@/layout/FullBleed'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'
import { canRunRunbooks } from '@/utils/connectionPolicy'
import { findRunbook } from './helpers'
import { useRunbooksRunnerStore } from './store'
import { useRunFlow } from './useRunFlow'
import Library from './sections/Library'
import RunbookForm, { NoRunbook, RUNBOOK_FORM_ID } from './sections/RunbookForm'
import Toolbar from './sections/Toolbar'

const COLLAPSED_WIDTH = 64

// A name the library does not hold opens with no params, as in CLJS.
function useRunbookFromUrl() {
  const [searchParams] = useSearchParams()
  const name = searchParams.get('runbook')
  const repository = searchParams.get('repository')
  const list = useRunbooksRunnerStore((s) => s.list)
  const openRunbook = useRunbooksRunnerStore((s) => s.openRunbook)

  useEffect(() => {
    if (!name || !repository || list.status !== 'success') return
    const found = findRunbook(list.repositories, name, repository)
    openRunbook({
      name,
      repository,
      commit: found?.repo.commit ?? null,
      metadata: found?.item.metadata || {},
      error: found?.item.error || null,
    })
  }, [name, repository, list, openRunbook])
}

function RunbooksMetadata() {
  const rows = useRunbooksRunnerStore((s) => s.metadataRows)
  const draft = useRunbooksRunnerStore((s) => s.metadataDraft)
  const keep = useRunbooksRunnerStore((s) => s.keepMetadata)
  const store = useRunbooksRunnerStore.getState()
  return (
    <MetadataPanel
      rows={rows}
      draft={draft}
      keep={keep}
      onRowChange={store.setMetadataRow}
      onDraftChange={store.setMetadataDraft}
      onAdd={store.addMetadata}
      onToggleKeep={store.toggleKeepMetadata}
    />
  )
}

function Runner() {
  const [, setSearchParams] = useSearchParams()
  const role = useRunbooksRunnerStore((s) => s.role)
  const runbook = useRunbooksRunnerStore((s) => s.runbook)
  const exec = useRunbooksRunnerStore((s) => s.exec)
  const search = useRunbooksRunnerStore((s) => s.search)
  const roleHasRule = useRunbooksRunnerStore((s) => s.roleHasRule)
  const calloutDismissed = useRunbooksRunnerStore((s) => s.calloutDismissed)
  const hasMetadata = useRunbooksRunnerStore(
    (s) => s.metadataRows.length > 0 || Boolean(s.metadataDraft.key || s.metadataDraft.value),
  )
  const parallel = useParallelModeStore(isParallelActive)
  const flow = useRunFlow()
  const [picking, setPicking] = useState(false)
  const [collapsed, setCollapsed] = useState(false)
  const [metadataOpen, setMetadataOpen] = useState(false)
  const [dark, toggleDark] = useDarkMode()
  const library = usePaneSize({ storageKey: 'runbook-x-panel-sizes', index: 0, fallback: 270, min: 270, max: 1000, axis: 'x' })
  const output = usePaneSize({ storageKey: 'runbook-y-panel-sizes', index: 1, fallback: 210, min: 96, max: 900, axis: 'y' })

  useEffect(() => {
    const store = useRunbooksRunnerStore.getState()
    store.clearExec()
    store.init()
  }, [])
  useRunbookFromUrl()

  const canRun = Boolean((role || parallel) && runbook)

  useEffect(() => {
    const onKeyDown = (e) => {
      if (e.key !== 'Enter' || !(e.metaKey || e.ctrlKey)) return
      const { role: current, runbook: open } = useRunbooksRunnerStore.getState()
      if (!open || !(current || isParallelActive(useParallelModeStore.getState()))) return
      e.preventDefault()
      document.getElementById(RUNBOOK_FORM_ID)?.requestSubmit()
    }
    document.addEventListener('keydown', onKeyDown)
    return () => document.removeEventListener('keydown', onKeyDown)
  }, [])

  const selectRunbook = (name, repository) => setSearchParams({ runbook: name, repository })
  const pickRole = (next) => {
    setPicking(false)
    setSearchParams({})
    useRunbooksRunnerStore.getState().selectRole(next)
  }
  const openDetails = () => {
    const id = exec.data?.session_id
    if (id) useSessionDetailsStore.getState().open(id, { prefill: { verb: 'exec' } })
  }
  const blocked = exec.data?.ai_analysis?.action === 'block_execution' ? exec.data.ai_analysis : null
  const showCallout = Boolean(role && !parallel && !calloutDismissed && role.mandatory_metadata_fields?.length)

  return (
    <FullBleed>
      <DarkScope dark={dark} h="100%" className={classes.workspace}>
        <Toolbar
          role={role}
          onPickRole={() => setPicking(true)}
          search={search}
          onSearch={useRunbooksRunnerStore.getState().setSearch}
          dark={dark}
          onToggleDark={toggleDark}
          metadataOpen={metadataOpen}
          hasMetadata={hasMetadata}
          onToggleMetadata={() => setMetadataOpen((o) => !o)}
          canRun={canRun}
          running={exec.status === 'loading' || flow.checking}
        />
        <Group gap={0} flex={1} mih={0} wrap="nowrap" align="stretch">
          <Box w={collapsed ? COLLAPSED_WIDTH : library.size} className={classes.pane}>
            <Library collapsed={collapsed} onToggleCollapse={() => setCollapsed((c) => !c)} onSelect={selectRunbook} />
          </Box>
          {!collapsed && <Box className={classes.handleX} aria-label="Resize library" {...library.handleProps} />}
          <Stack gap={0} flex={1} miw={OTHER_MIN}>
            <Box flex={1} mih={OTHER_MIN} pos="relative">
              {runbook ? (
                <RunbookForm key={`${runbook.repository}::${runbook.name}`} runbook={runbook} onRun={flow.start} />
              ) : (
                <NoRunbook />
              )}
              {showCallout && (
                <CalloutStack>
                  <RequirementsCallout onDismiss={useRunbooksRunnerStore.getState().dismissCallout} />
                </CalloutStack>
              )}
              {roleHasRule && exec.status === 'loading' && <AnalyzerThinking />}
              {blocked && (
                <AnalyzerBlocked key={exec.data.session_id} title={blocked.title} explanation={blocked.explanation} />
              )}
            </Box>
            <Box className={classes.handleY} aria-label="Resize output" {...output.handleProps} />
            <Box h={output.size} className={classes.pane}>
              <OutputPanel exec={exec} role={role} subtype={roleKind(role)} parallel={parallel} dark={dark} onDetails={openDetails} />
            </Box>
          </Stack>
          {metadataOpen && (
            <Box w={300} className={classes.pane}>
              <RunbooksMetadata />
            </Box>
          )}
        </Group>
      </DarkScope>

      <RolePicker opened={picking} onClose={() => setPicking(false)} selectedName={role?.name} onSelect={pickRole} isValid={canRunRunbooks} />
      <RequiredMetadataModal {...flow.metadata} />
      <JiraPromptGate {...flow.jira} />
      <SelectionModal />
      <ExecutionSummary />
      <Modal opened={Boolean(flow.dialog)} onClose={flow.closeDialog} title={flow.dialog?.title} size={480}>
        <Stack gap="lg">
          <Text size="sm">{flow.dialog?.text}</Text>
          <Group justify="flex-end">
            <Button variant="secondary" size="sm" onClick={flow.closeDialog}>
              Cancel
            </Button>
          </Group>
        </Stack>
      </Modal>
    </FullBleed>
  )
}

export default function Runbooks() {
  useLayoutEffect(() => {
    useParallelModeStore.getState().syncFromLegacy()
  }, [])
  return <Runner />
}
