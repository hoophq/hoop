import { useEffect, useLayoutEffect, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { Box, Group, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import DarkScope from '@/components/DarkScope'
import Modal from '@/components/Modal'
import JiraPromptGate from '@/features/JiraPromptGate'
import {
  ExecutionSummary,
  ParallelModePromotion,
  SelectionModal,
  isParallelActive,
  useParallelModeStore,
} from '@/features/ParallelMode'
import FullBleed from '@/layout/FullBleed'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'
import { findRunbook, roleKind } from './helpers'
import { useRunbooksRunnerStore } from './store'
import { usePaneSize } from './usePaneSize'
import { useRunFlow } from './useRunFlow'
import Library from './sections/Library'
import MetadataPanel from './sections/MetadataPanel'
import OutputPanel from './sections/OutputPanel'
import { AnalyzerBlocked, AnalyzerThinking, RequirementsCallout } from './sections/Overlays'
import RequiredMetadataModal from './sections/RequiredMetadataModal'
import RolePicker from './sections/RolePicker'
import RunbookForm, { NoRunbook, RUNBOOK_FORM_ID } from './sections/RunbookForm'
import Toolbar from './sections/Toolbar'
import classes from './Runbooks.module.css'

// Shared with the CLJS runner and Web Terminal.
const DARK_KEY = 'dark-mode'
const COLLAPSED_WIDTH = 64

const readDark = () => {
  try {
    return localStorage.getItem(DARK_KEY) === 'true'
  } catch {
    return false
  }
}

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
  const [dark, setDark] = useState(readDark)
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
  const toggleDark = () => {
    setDark((d) => {
      try {
        localStorage.setItem(DARK_KEY, String(!d))
      } catch {
        // storage off: the theme lasts for this page only
      }
      return !d
    })
  }

  const blocked = exec.data?.ai_analysis?.action === 'block_execution' ? exec.data.ai_analysis : null
  const showCallout = Boolean(role && !calloutDismissed && role.mandatory_metadata_fields?.length)

  return (
    <FullBleed>
      <DarkScope dark={dark} h="100%" className={classes.runner}>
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
          running={exec.status === 'loading'}
        />
        <Group gap={0} flex={1} mih={0} wrap="nowrap" align="stretch">
          <Box w={collapsed ? COLLAPSED_WIDTH : library.size} className={classes.pane}>
            <Library collapsed={collapsed} onToggleCollapse={() => setCollapsed((c) => !c)} onSelect={selectRunbook} />
          </Box>
          {!collapsed && <Box className={classes.handleX} aria-label="Resize library" {...library.handleProps} />}
          <Stack gap={0} flex={1} miw={0}>
            <Box flex={1} mih={0} pos="relative">
              {runbook ? (
                <RunbookForm key={`${runbook.repository}::${runbook.name}`} runbook={runbook} onRun={flow.start} />
              ) : (
                <NoRunbook />
              )}
              {showCallout && <RequirementsCallout onDismiss={useRunbooksRunnerStore.getState().dismissCallout} />}
              {roleHasRule && exec.status === 'loading' && <AnalyzerThinking />}
              {blocked && (
                <AnalyzerBlocked key={exec.data.session_id} title={blocked.title} explanation={blocked.explanation} />
              )}
            </Box>
            <Box className={classes.handleY} aria-label="Resize output" {...output.handleProps} />
            <Box h={output.size} className={classes.pane}>
              <OutputPanel role={role} subtype={roleKind(role)} parallel={parallel} dark={dark} onDetails={openDetails} />
            </Box>
          </Stack>
          {metadataOpen && (
            <Box w={300} className={classes.pane}>
              <MetadataPanel />
            </Box>
          )}
        </Group>
      </DarkScope>

      <RolePicker opened={picking} onClose={() => setPicking(false)} selectedName={role?.name} onSelect={pickRole} />
      <RequiredMetadataModal {...flow.metadata} />
      <JiraPromptGate {...flow.jira} />
      <SelectionModal />
      <ExecutionSummary />
      <Modal opened={Boolean(flow.dialog)} onClose={flow.closeDialog} title={flow.dialog?.title} size={480}>
        <Stack gap="lg">
          <Text size="sm">{flow.dialog?.text}</Text>
          <Group justify="flex-end">
            <Button variant="secondary" size="sm" onClick={flow.closeDialog}>
              Close
            </Button>
          </Group>
        </Stack>
      </Modal>
    </FullBleed>
  )
}

export default function Runbooks() {
  const promotionSeen = useParallelModeStore((s) => s.promotionSeen)
  useLayoutEffect(() => {
    useParallelModeStore.getState().syncFromLegacy()
  }, [])
  return promotionSeen ? <Runner /> : <ParallelModePromotion />
}
