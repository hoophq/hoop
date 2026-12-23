import { useNavigate } from 'react-router-dom'
import { Anchor, Group, Stack, Text } from '@mantine/core'
import { Check, Clock2, EyeOff, ShieldX, Workflow } from 'lucide-react'
import Avatar from '@/components/Avatar'
import Badge from '@/components/Badge'
import RuleTrafficBadge from '@/components/RuleTrafficBadge'
import SimpleTable from '@/components/SimpleTable'
import Tooltip from '@/components/Tooltip'
import { formatFullDate } from '@/utils/datetime'
import { TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'
import {
  VERDICT_ALLOWED,
  VERDICT_DENIED,
  VERDICT_HELD,
  VERDICT_MASKED,
  VERDICT_READY,
  isLive,
  sessionSource,
  sessionUserName,
  sessionVerdict,
  shortCorrelationId,
  workflowPath,
} from '../helpers'
import classes from './SessionsTable.module.css'

const VERDICTS = {
  [VERDICT_ALLOWED]: { label: 'Allowed', color: 'green', Icon: Check, hint: 'Ran as sent.' },
  [VERDICT_MASKED]: { label: 'Masked', color: 'gray', Icon: EyeOff, hint: 'Ran. Hoop masked data in the output.' },
  [VERDICT_HELD]: { label: 'Held', color: 'amber', Icon: Clock2, hint: 'Waits for an Approval.' },
  [VERDICT_READY]: { label: 'Held', color: 'amber', Icon: Clock2, hint: 'Approved. Did not run yet.' },
  [VERDICT_DENIED]: { label: 'Denied', color: 'red', Icon: ShieldX, hint: 'Hoop stopped it.' },
}

function VerdictBadge({ session }) {
  const v = VERDICTS[sessionVerdict(session)]
  return (
    <Tooltip label={v.hint}>
      <Badge tag chip variant="light" color={v.color} icon={<v.Icon size={12} aria-hidden="true" />}>
        {v.label}
      </Badge>
    </Tooltip>
  )
}

function WorkflowChip({ correlationId }) {
  const navigate = useNavigate()
  return (
    <Tooltip label={`View workflow ${correlationId}`}>
      <Badge
        tag
        chip
        variant="light"
        color="indigo"
        component="button"
        type="button"
        className={classes.workflowChip}
        icon={<Workflow size={12} aria-hidden="true" />}
        onClick={(event) => {
          event.stopPropagation()
          navigate(workflowPath(correlationId))
        }}
      >
        {shortCorrelationId(correlationId)}
      </Badge>
    </Tooltip>
  )
}

// Line 1: the name the user sees today. Line 2: what that name is.
function SourceCell({ session, onOpen }) {
  const source = sessionSource(session)
  const sidecar = session.metadata?.sidecar
  const detail =
    source === TRAFFIC_SIDECAR
      ? [sidecar?.listener && `Listener ${sidecar.listener}`, sidecar?.name && `on ${sidecar.name}`]
          .filter(Boolean)
          .join(' ') || 'Listener'
      : `Resource Role · ${session.connection_subtype || session.type}`
  return (
    <Stack gap={4}>
      <Anchor
        component="button"
        type="button"
        size="sm"
        fw={600}
        c="inherit"
        ta="left"
        onClick={(event) => {
          event.stopPropagation()
          onOpen(session)
        }}
      >
        {session.connection}
      </Anchor>
      <Group gap="xs" wrap="nowrap">
        <RuleTrafficBadge traffic={source} />
        <Text size="xs" c="dimmed" truncate="end">
          {detail}
        </Text>
      </Group>
    </Stack>
  )
}

function UserCell({ session }) {
  const name = sessionUserName(session)
  return (
    <Group gap="sm" wrap="nowrap">
      <Avatar size={24} color="gray" variant="light" name={name} />
      <Text size="sm" truncate="end">
        {name}
      </Text>
    </Group>
  )
}

export default function SessionsTable({ sessions, onOpen }) {
  return (
    <SimpleTable legacyStandalone highlightOnHover scrollable>
      <SimpleTable.Thead>
        <SimpleTable.Tr>
          <SimpleTable.Th>User</SimpleTable.Th>
          <SimpleTable.Th>Source</SimpleTable.Th>
          <SimpleTable.Th>Verdict</SimpleTable.Th>
          <SimpleTable.Th>Started</SimpleTable.Th>
        </SimpleTable.Tr>
      </SimpleTable.Thead>
      <SimpleTable.Tbody>
        {sessions.map((s) => (
          <SimpleTable.Tr key={s.id} className={classes.row} onClick={() => onOpen(s)}>
            <SimpleTable.Td miw={200}>
              <UserCell session={s} />
            </SimpleTable.Td>
            <SimpleTable.Td miw={280}>
              <SourceCell session={s} onOpen={onOpen} />
            </SimpleTable.Td>
            <SimpleTable.Td miw={180}>
              <Group gap="xs">
                <VerdictBadge session={s} />
                {isLive(s) && (
                  <Badge variant="active" dot>
                    Live
                  </Badge>
                )}
                {s.correlation_id?.trim() && <WorkflowChip correlationId={s.correlation_id.trim()} />}
              </Group>
            </SimpleTable.Td>
            <SimpleTable.Td miw={160}>
              <Text size="xs" c="dimmed">
                {formatFullDate(s.start_date)}
              </Text>
            </SimpleTable.Td>
          </SimpleTable.Tr>
        ))}
      </SimpleTable.Tbody>
    </SimpleTable>
  )
}
