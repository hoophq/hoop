import { lazy, Suspense, useMemo, useState } from 'react'
import { Box, Center, Group, Loader, Stack, Text, UnstyledButton } from '@mantine/core'
import { Braces, Clock, Copy, FileText, Sheet, SquareArrowOutUpRight, TriangleAlert } from 'lucide-react'
import ActionMenu from '@/components/ActionMenu'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import Tabs from '@/components/Tabs'
import TerminalBanner from '@/features/ActivationJourney/TerminalBanner'
import { downloadOutput } from '@/features/SessionDetails/viewers/exec/download'
import {
  SQL_SUBTYPES,
  isClipped,
  isTabular,
  parseMatrix,
  sanitizeOutput,
  splitLines,
} from '@/features/SessionDetails/viewers/exec/output'
import VirtualLines from '@/features/SessionDetails/viewers/exec/VirtualLines'
import { useUserStore } from '@/stores/useUserStore'
import { clockTime, hasRows, needsMatrix, timeElapsed } from './helpers'
import classes from './RunWorkspace.module.css'

const ResultsTable = lazy(() => import('@/features/SessionDetails/viewers/exec/ResultsTable'))

// Shared with the Web Terminal: the last output tab picked on either page.
const TAB_KEY = 'webclient-selected-tab'
const LOGS = 'Logs'
const TABULAR = 'Tabular'

const readTab = () => {
  try {
    return localStorage.getItem(TAB_KEY) || LOGS
  } catch {
    return LOGS
  }
}

const EXECUTED = new Set(['success', 'running', 'failure'])

const stamp = (ms) => `${clockTime()} [cost ${timeElapsed(ms)}]`

function Note({ children }) {
  return (
    <Box p="sm" className={classes.output}>
      {children}
    </Box>
  )
}

function Logs({ exec, lines, clipped, canExport, onDetails }) {
  const { status, data } = exec
  if (status === 'loading') {
    return (
      <Note>
        <Group gap="sm">
          <Loader size="xs" />
          <Text size="sm">Running</Text>
        </Group>
      </Note>
    )
  }
  if (status === 'running') {
    return (
      <Note>
        <Group align="flex-start" gap="sm" wrap="nowrap">
          <Clock size={18} aria-hidden />
          <Stack gap="xs" align="flex-start">
            <Text size="sm" fw={500}>
              Session is still running
            </Text>
            <Text size="sm" c="dimmed">
              The gateway timed out after 50s waiting for the result. Your session keeps running in the background.
            </Text>
            {data?.session_id && (
              <>
                <Button variant="secondary" size="sm" onClick={onDetails}>
                  View session details
                </Button>
                <Text size="xs" c="dimmed" ff="monospace">{`Session: ${data.session_id}`}</Text>
              </>
            )}
          </Stack>
        </Group>
      </Note>
    )
  }
  if (status === 'failure') {
    return (
      <Note>
        <Text size="sm">There was an error to get the logs for this task</Text>
        {data?.message && (
          <Text size="sm" c="dimmed" className={classes.preWrap}>
            {data.message}
          </Text>
        )}
        <Text size="sm" c="dimmed">
          {stamp(data?.execution_time)}
        </Text>
      </Note>
    )
  }
  if (status === 'success' && data?.has_review) {
    return (
      <Note>
        <UnstyledButton onClick={onDetails} className={classes.reviewNote}>
          <Text size="sm">This task needs approval. Click here to see the details.</Text>
        </UnstyledButton>
        <Text size="sm" c="dimmed">
          {stamp(data.execution_time)}
        </Text>
      </Note>
    )
  }
  if (status === 'success') {
    return (
      <Stack gap="xs" p="sm" h="100%" className={classes.output}>
        {clipped > 0 && (
          <Alert color="amber" icon={<TriangleAlert size={16} />}>
            {`${clipped} ${clipped === 1 ? 'line' : 'lines'} longer than 10 KB clipped for display.${
              canExport ? ' Use the output menu to download or copy the complete result.' : ''
            }`}
          </Alert>
        )}
        <Box flex={1} mih={96} aria-live="off">
          <VirtualLines lines={lines} />
        </Box>
        <Text size="sm" c="dimmed">
          {stamp(data?.execution_time)}
        </Text>
      </Stack>
    )
  }
  return (
    <Note>
      <Text size="sm">No logs to show</Text>
    </Note>
  )
}

export default function OutputPanel({ exec, role, subtype, parallel, dark, onDetails }) {
  const disableClipboard = useUserStore((s) => s.disableClipboard)
  const disableDownload = useUserStore((s) => s.disableSessionsDownload)
  const [tab, setTab] = useState(readTab)
  const sql = SQL_SUBTYPES.has(subtype)
  const showTabular = sql && !parallel
  const current = tab === TABULAR && showTabular ? TABULAR : LOGS

  const output = useMemo(
    () => (exec.status === 'success' ? sanitizeOutput(exec.data?.output || '', subtype) : ''),
    [exec, subtype],
  )
  const lines = useMemo(() => splitLines(output), [output])
  const clipped = useMemo(() => lines.filter(isClipped).length, [lines])
  const buildMatrix = needsMatrix({ sql, output, tabularTab: current === TABULAR })
  const parsed = useMemo(() => (buildMatrix ? parseMatrix(output, subtype) : null), [buildMatrix, output, subtype])
  // Unparsed, a newline after the header is enough to offer CSV and JSON, as in CLJS.
  const tabular = parsed ? isTabular(parsed) : Boolean(sql) && hasRows(output)
  const sessionId = exec.data?.session_id

  const pick = (value) => {
    if (!value) return
    try {
      localStorage.setItem(TAB_KEY, value)
    } catch {
      // storage off: the tab lasts for this page only
    }
    setTab(value)
  }

  const exportProps = {
    output,
    matrix: parsed?.matrix,
    sessionId,
    connectionName: null,
    largeOutput: false,
  }
  const canCopy = Boolean(output) && !disableClipboard
  const canDownload = Boolean(output) && !disableDownload

  return (
    <Stack gap={0} h="100%" className={classes.outputPanel} data-dark={dark || undefined}>
      <Group justify="space-between" wrap="nowrap" pr="xs">
        <Tabs value={current} onChange={pick}>
          <Tabs.List aria-label="Output tabs">
            <Tabs.Tab value={LOGS} data-focus-after-editor>
              Logs
            </Tabs.Tab>
            {showTabular && <Tabs.Tab value={TABULAR}>Tabular</Tabs.Tab>}
          </Tabs.List>
        </Tabs>
        {sessionId && (
          <ActionMenu width={220}>
            <ActionMenu.Item leftSection={<SquareArrowOutUpRight size={16} />} onClick={onDetails}>
              View session details
            </ActionMenu.Item>
            {canCopy && (
              <ActionMenu.Item leftSection={<Copy size={16} />} onClick={() => navigator.clipboard.writeText(output)}>
                Copy logs content
              </ActionMenu.Item>
            )}
            {canDownload && <ActionMenu.Divider />}
            {canDownload && (
              <ActionMenu.Item leftSection={<FileText size={16} />} onClick={() => downloadOutput(exportProps, 'txt')}>
                Download as TXT
              </ActionMenu.Item>
            )}
            {canDownload && tabular && (
              <ActionMenu.Item leftSection={<Sheet size={16} />} onClick={() => downloadOutput(exportProps, 'csv')}>
                Download as CSV
              </ActionMenu.Item>
            )}
            {canDownload && tabular && (
              <ActionMenu.Item leftSection={<Braces size={16} />} onClick={() => downloadOutput(exportProps, 'json')}>
                Download as JSON
              </ActionMenu.Item>
            )}
          </ActionMenu>
        )}
      </Group>
      <TerminalBanner connection={role} subtype={subtype} executed={EXECUTED.has(exec.status)} />
      <Box flex={1} mih={0} role="tabpanel" aria-label={current === TABULAR ? 'Tabular output' : 'Logs output'}>
        {current === TABULAR ? (
          exec.status === 'loading' ? (
            <Center h="100%">
              <Loader size="sm" />
            </Center>
          ) : (
            <Suspense fallback={null}>
              <Box p="sm" h="100%">
                <ResultsTable heads={parsed?.heads || []} body={parsed?.body || []} fill />
              </Box>
            </Suspense>
          )
        ) : (
          <Logs exec={exec} lines={lines} clipped={clipped} canExport={canCopy || canDownload} onDetails={onDetails} />
        )}
      </Box>
    </Stack>
  )
}
