import { Group, Image, Stack, Text } from '@mantine/core'
import { ArrowUpRight, ChevronDown, ChevronRight, Clock2, ShieldAlert } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import CodeSnippet from '@/components/CodeSnippet'
import SimpleTable from '@/components/SimpleTable'
import Table from '@/components/Table'
import Tooltip from '@/components/Tooltip'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { formatFullDate } from '@/utils/datetime'
import { STEP_FAILED, STEP_RUNNING, formatDuration, stepDurationMs, stepStatus } from '../helpers'

const COLUMNS = [
  { key: 'toggle', label: 'Details', width: 'max-content', labelHidden: true, control: 'toggle' },
  { key: 'step', label: 'Resource Role', width: 'minmax(0, 2fr)' },
  { key: 'duration', label: 'Duration', width: 'max-content' },
  { key: 'status', label: 'Status', width: 'max-content' },
]

const STATUS_BADGES = {
  [STEP_RUNNING]: { label: 'Running', variant: 'warning', icon: <Clock2 size={12} aria-hidden="true" /> },
  [STEP_FAILED]: { label: 'Failed', variant: 'danger' },
  success: { label: 'Success', variant: 'active' },
}

function StepDetails({ id, session, detail, onOpenSession }) {
  let content
  if (!detail || detail.status === 'loading') {
    content = <Text c="dimmed">Loading details…</Text>
  } else if (detail.status === 'error') {
    content = <Text c="red">Could not load the details of this Session.</Text>
  } else {
    const full = detail.data
    const script = full.script?.data ?? ''
    const hits = full.guardrails_info?.length ?? 0
    content = (
      <Stack gap="md">
        <Stack gap="xs">
          <Text fw={600}>Script</Text>
          {script.trim() ? <CodeSnippet code={script} /> : <Text c="dimmed">No content</Text>}
        </Stack>
        <SimpleTable>
          <SimpleTable.Tbody>
            <SimpleTable.Tr>
              <SimpleTable.Th>Created by</SimpleTable.Th>
              <SimpleTable.Td>
                <Group gap="xs">
                  {full.user_name || full.user || '—'}
                  {full.identity_type === 'machine' && (
                    <Badge tag variant="light" color="gray">
                      machine
                    </Badge>
                  )}
                </Group>
              </SimpleTable.Td>
            </SimpleTable.Tr>
            {full.start_date && (
              <SimpleTable.Tr>
                <SimpleTable.Th>Created at</SimpleTable.Th>
                <SimpleTable.Td>{formatFullDate(full.start_date)}</SimpleTable.Td>
              </SimpleTable.Tr>
            )}
            {full.end_date && (
              <SimpleTable.Tr>
                <SimpleTable.Th>Finished at</SimpleTable.Th>
                <SimpleTable.Td>{formatFullDate(full.end_date)}</SimpleTable.Td>
              </SimpleTable.Tr>
            )}
            {hits > 0 && (
              <SimpleTable.Tr>
                <SimpleTable.Th>Guardrails</SimpleTable.Th>
                <SimpleTable.Td>
                  <Badge tag chip variant="light" color="red" icon={<ShieldAlert size={12} aria-hidden="true" />}>
                    {`${hits} ${hits === 1 ? 'hit' : 'hits'}`}
                  </Badge>
                </SimpleTable.Td>
              </SimpleTable.Tr>
            )}
          </SimpleTable.Tbody>
        </SimpleTable>
      </Stack>
    )
  }

  return (
    <Table.Panel id={id}>
      <Stack gap="md" align="flex-start">
        {content}
        <Button
          variant="secondary"
          size="sm"
          leftSection={<ArrowUpRight size={16} />}
          onClick={() => onOpenSession(detail?.status === 'ready' ? detail.data : session)}
        >
          Open full Session
        </Button>
      </Stack>
    </Table.Panel>
  )
}

export default function WorkflowSteps({ sessions, details, expanded, onExpandedChange, onOpenSession }) {
  const getIcon = useConnectionIconGetter()
  const toggle = (id) =>
    onExpandedChange(expanded.includes(id) ? expanded.filter((x) => x !== id) : [...expanded, id])

  return (
    <Table columns={COLUMNS} aria-label="Workflow Sessions">
      {sessions.map((session) => {
        const open = expanded.includes(session.id)
        const panelId = `workflow-step-${session.id}`
        const name = session.connection || session.role_name || '—'
        const badge = STATUS_BADGES[stepStatus(session)]
        return [
          <Table.Row key={session.id} onClick={() => toggle(session.id)}>
            <Table.Cell column="toggle">
              <Tooltip label={open ? 'Hide details' : 'Show details'}>
                <ActionIcon
                  variant="subtle"
                  aria-label={`${open ? 'Hide' : 'Show'} the details of ${name}`}
                  aria-expanded={open}
                  aria-controls={panelId}
                  onClick={() => toggle(session.id)}
                >
                  {open ? <ChevronDown size={16} /> : <ChevronRight size={16} />}
                </ActionIcon>
              </Tooltip>
            </Table.Cell>
            <Table.Cell column="step">
              <Group gap="sm" wrap="nowrap" miw={0}>
                <Image
                  src={getIcon({ subtype: session.connection_subtype, type: session.type })}
                  w={20}
                  h={20}
                  fit="contain"
                  alt=""
                />
                <Text fw={600} truncate>
                  {name}
                </Text>
                {session.connection_subtype && (
                  <Badge tag variant="light" color="gray">
                    {session.connection_subtype}
                  </Badge>
                )}
              </Group>
            </Table.Cell>
            <Table.Cell column="duration">
              <Text size="sm" c="dimmed" ff="monospace">
                {formatDuration(stepDurationMs(session))}
              </Text>
            </Table.Cell>
            <Table.Cell column="status">
              <Badge variant={badge.variant} icon={badge.icon}>
                {badge.label}
              </Badge>
            </Table.Cell>
          </Table.Row>,
          open && (
            <StepDetails
              key={panelId}
              id={panelId}
              session={session}
              detail={details[session.id]}
              onOpenSession={onOpenSession}
            />
          ),
        ]
      })}
    </Table>
  )
}
