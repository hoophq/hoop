import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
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
import { readStorage } from '@/features/RunWorkspace/helpers'
import workspace from '@/features/RunWorkspace/RunWorkspace.module.css'
import { useDarkMode } from '@/features/RunWorkspace/useDarkMode'
import FullBleed from '@/layout/FullBleed'
import { federationOutcomeSnackbar } from '@/pages/Roles/Configure/utils/federation'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'
import { useUserStore } from '@/stores/useUserStore'
import { canRunInTerminal } from '@/utils/connectionPolicy'
import { showSnackbar } from '@/utils/snackbar'
import {
  PANE_SIZES_KEY,
  SAVE_STATUS,
  SELECTED_CONNECTION_KEY,
  defaultLanguage,
  hasSchemaPanel,
  needsRequirementsCallout,
  readDraft,
  roleKind,
  roleNameFromEdn,
  runBlockedByOAuth,
  schemaNeedsLoad,
  writeDraft,
} from './helpers'
import { useTerminalSchemaStore } from './schemaStore'
import { useTerminalStore } from './store'
import { useRunFlow } from './useRunFlow'
import { FederationCallout, StdinBar } from './sections/Callouts'
import Editor from './sections/Editor'
import Footer from './sections/Footer'
import Quickstart from './sections/Quickstart'
import SchemaPanel from './sections/SchemaPanel'
import ShortcutsModal from './sections/ShortcutsModal'
import SkipTo from './sections/SkipTo'
import Toolbar from './sections/Toolbar'

const COLLAPSED_WIDTH = 64
const DRAFT_DEBOUNCE_MS = 750

function TerminalMetadata() {
  const rows = useTerminalStore((s) => s.metadataRows)
  const draft = useTerminalStore((s) => s.metadataDraft)
  const keep = useTerminalStore((s) => s.keepMetadata)
  const store = useTerminalStore.getState()
  return (
    <MetadataPanel
      rows={rows}
      draft={draft}
      keep={keep}
      onRowChange={store.setMetadataRow}
      onDraftChange={store.setMetadataDraft}
      onAdd={store.addMetadata}
      onToggleKeep={store.toggleKeepMetadata}
      addOnEnter
    />
  )
}

// The draft saves 750 ms after the last keystroke, and on leaving the page.
function useDraft() {
  const [script, setScript] = useState(readDraft)
  const [saveStatus, setSaveStatus] = useState(SAVE_STATUS.SAVED)
  const timer = useRef(null)
  const pending = useRef(null)

  const flush = useCallback(() => {
    clearTimeout(timer.current)
    timer.current = null
    if (pending.current === null) return
    const code = pending.current
    pending.current = null
    setSaveStatus(writeDraft(code))
  }, [])

  useEffect(() => flush, [flush])

  const onChange = useCallback(
    (value) => {
      setScript(value)
      setSaveStatus(SAVE_STATUS.EDITED)
      pending.current = value
      clearTimeout(timer.current)
      timer.current = setTimeout(flush, DRAFT_DEBOUNCE_MS)
    },
    [flush],
  )

  return { script, saveStatus, onChange }
}

// ?role= picks the role, as the CLJS Terminal. Picking a role writes it back.
function useRoleInUrl() {
  const [searchParams, setSearchParams] = useSearchParams()
  const urlRole = searchParams.get('role')
  const mounted = useRef(false)
  const lastUrlRole = useRef(undefined)

  const writeRole = useCallback(
    (name) => {
      if (!name || !mounted.current) return
      // The updater's `prev` is the URL of the last render: it would restore params removed since.
      const next = new URLSearchParams(window.location.search)
      if (next.get('role') === name) return
      next.set('role', name)
      setSearchParams(next, { replace: true })
    },
    [setSearchParams],
  )

  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  useEffect(() => {
    if (lastUrlRole.current === urlRole) return
    const first = lastUrlRole.current === undefined
    lastUrlRole.current = urlRole
    const store = useTerminalStore.getState()
    if (first) {
      // Another role in the URL than the saved one: its database does not apply.
      const saved = roleNameFromEdn(readStorage(SELECTED_CONNECTION_KEY))
      if (urlRole && urlRole !== saved) useTerminalSchemaStore.getState().clear()
      store.init(urlRole)?.then(() => writeRole(useTerminalStore.getState().role?.name))
      return
    }
    if (!urlRole || urlRole === store.role?.name) return
    store.switchRole(urlRole)
  }, [urlRole, writeRole])

  return writeRole
}

// The Google consent callback returns here with ?federation_oauth=success|error.
function useFederationOutcome() {
  const [searchParams, setSearchParams] = useSearchParams()
  const outcome = searchParams.get('federation_oauth')
  useEffect(() => {
    if (!outcome) return
    showSnackbar(federationOutcomeSnackbar(outcome, searchParams.get('reason')))
    const role = searchParams.get('role')
    const next = new URLSearchParams(searchParams)
    next.delete('federation_oauth')
    next.delete('reason')
    setSearchParams(next, { replace: true })
    if (outcome === 'success' && role) useTerminalStore.getState().loadOAuthStatus(role)
  }, [outcome, searchParams, setSearchParams])
}

function Workspace() {
  const role = useTerminalStore((s) => s.role)
  const exec = useTerminalStore((s) => s.exec)
  const language = useTerminalStore((s) => s.language)
  const roleHasRule = useTerminalStore((s) => s.roleHasRule)
  const oauthStatus = useTerminalStore((s) => s.oauthStatus)
  const calloutDismissed = useTerminalStore((s) => s.calloutDismissed)
  const jiraEnabled = useTerminalStore((s) => s.jiraEnabled)
  const hasMetadata = useTerminalStore(
    (s) => s.metadataRows.length > 0 || Boolean(s.metadataDraft.key || s.metadataDraft.value),
  )
  const clipboardDisabled = useUserStore((s) => s.disableClipboard)
  const parallel = useParallelModeStore(isParallelActive)
  const flow = useRunFlow()
  const draft = useDraft()
  const writeRole = useRoleInUrl()
  useFederationOutcome()
  const [picking, setPicking] = useState(false)
  const [collapsed, setCollapsed] = useState(false)
  const [metadataOpen, setMetadataOpen] = useState(false)
  const [shortcutsOpen, setShortcutsOpen] = useState(false)
  const [dark, toggleDark] = useDarkMode()
  const schemaPane = usePaneSize({ storageKey: null, index: 0, fallback: 400, min: 250, max: 400, axis: 'x' })
  const output = usePaneSize({ storageKey: PANE_SIZES_KEY, index: 1, fallback: 210, min: 96, max: 900, axis: 'y' })

  const kind = roleKind(role)
  const showSchema = hasSchemaPanel(role)
  const schemaRole = showSchema && role.access_schema !== 'disabled' ? role.name : null
  const schemaFor = useTerminalSchemaStore((s) => s.roleName)
  const schemaKind = useTerminalSchemaStore((s) => s.kind)
  useEffect(() => {
    if (!schemaNeedsLoad({ role: schemaRole, kind, loaded: { roleName: schemaFor, kind: schemaKind } })) return
    useTerminalSchemaStore.getState().load(useTerminalStore.getState().role, kind)
  }, [schemaRole, kind, schemaFor, schemaKind])

  const canRun = Boolean(role || parallel)
  const running = exec.status === 'loading' || flow.checking
  const run = (script) => {
    if (canRun) flow.start(script)
  }

  const pickRole = (next) => {
    setPicking(false)
    useTerminalStore.getState().selectRole(next)
    writeRole(next.name)
  }
  const openDetails = () => {
    const id = exec.data?.session_id
    if (id) useSessionDetailsStore.getState().open(id, { prefill: { verb: 'exec' } })
  }
  const setLanguage = (value) => {
    useTerminalStore.getState().setLanguage(value === defaultLanguage(role) ? null : value)
  }

  const analysis = exec.data?.ai_analysis
  const blocked = analysis?.action === 'block_execution' ? analysis : null
  const oauthMissing = oauthStatus?.provider === 'gcp_oauth' && !oauthStatus.connected
  const oauthBlocked = runBlockedByOAuth(exec)
  const showRequirements = Boolean(role) && !parallel && !calloutDismissed && needsRequirementsCallout(role, jiraEnabled)
  const showFederation = Boolean(role) && (oauthMissing || oauthBlocked)

  return (
    <FullBleed>
      <DarkScope dark={dark} h="100%" className={workspace.workspace} component="section" aria-label="Terminal">
        <Toolbar
          role={role}
          parallel={parallel}
          onPickRole={() => setPicking(true)}
          dark={dark}
          onToggleDark={toggleDark}
          metadataOpen={metadataOpen}
          hasMetadata={hasMetadata}
          onToggleMetadata={() => setMetadataOpen((o) => !o)}
          canRun={canRun}
          running={running}
          onRun={() => run(draft.script)}
        />
        <Group gap={0} flex={1} mih={0} wrap="nowrap" align="stretch">
          {showSchema && (
            <>
              <Box w={collapsed ? COLLAPSED_WIDTH : schemaPane.size} className={workspace.pane}>
                <SchemaPanel role={role} collapsed={collapsed} onToggleCollapse={() => setCollapsed((c) => !c)} />
              </Box>
              {!collapsed && (
                <Box className={workspace.handleX} aria-label="Resize database schema" {...schemaPane.handleProps} />
              )}
            </>
          )}
          <Stack gap={0} flex={1} miw={OTHER_MIN}>
            <Stack gap={0} flex={1} mih={OTHER_MIN} pos="relative" role="region" aria-label="Script editor">
              <SkipTo selector="[data-run-button]">Skip to Run button</SkipTo>
              {role?.type === 'custom' && <StdinBar command={role.command} />}
              <Editor
                value={draft.script}
                onChange={draft.onChange}
                language={language || defaultLanguage(role)}
                dark={dark}
                clipboardDisabled={clipboardDisabled}
                onRun={run}
              />
              {(showRequirements || showFederation) && (
                <CalloutStack>
                  {showRequirements && <RequirementsCallout onDismiss={useTerminalStore.getState().dismissCallout} />}
                  {showFederation && <FederationCallout key={role.name} roleName={role.name} blocked={oauthBlocked} />}
                </CalloutStack>
              )}
              {roleHasRule && exec.status === 'loading' && <AnalyzerThinking />}
              {roleHasRule && blocked && (
                <AnalyzerBlocked key={exec.data.session_id} title={blocked.title} explanation={blocked.explanation} />
              )}
            </Stack>
            <Box className={workspace.handleY} aria-label="Resize output" {...output.handleProps} />
            <Stack
              gap={0}
              h={output.size}
              className={workspace.pane}
              role="region"
              aria-label="Script output"
              data-output-region
              tabIndex={-1}
            >
              <Box flex={1} className={workspace.pane}>
                <OutputPanel exec={exec} role={role} subtype={kind} parallel={parallel} dark={dark} onDetails={openDetails} />
              </Box>
              <Footer
                saveStatus={draft.saveStatus}
                exec={exec}
                language={language || defaultLanguage(role)}
                onLanguageChange={setLanguage}
                onOpenShortcuts={() => setShortcutsOpen(true)}
              />
            </Stack>
          </Stack>
          {metadataOpen && (
            <Box w="25%" className={workspace.pane}>
              <TerminalMetadata />
            </Box>
          )}
        </Group>
      </DarkScope>

      <RolePicker
        opened={picking}
        onClose={() => setPicking(false)}
        selectedName={role?.name}
        onSelect={pickRole}
        isValid={canRunInTerminal}
      />
      <RequiredMetadataModal {...flow.metadata} />
      <JiraPromptGate {...flow.jira} />
      <SelectionModal />
      <ExecutionSummary />
      <ShortcutsModal opened={shortcutsOpen} onClose={() => setShortcutsOpen(false)} />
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

export default function Terminal() {
  const roles = useTerminalStore((s) => s.roles)

  useLayoutEffect(() => {
    useParallelModeStore.getState().syncFromLegacy()
    const store = useTerminalStore.getState()
    store.clearExec()
    store.loadRoles()
    store.loadJiraIntegration()
  }, [])

  // The editor shows while the roles load, as in CLJS.
  if (roles.status === 'success' && roles.empty) {
    return (
      <FullBleed>
        <Quickstart />
      </FullBleed>
    )
  }
  return <Workspace />
}
