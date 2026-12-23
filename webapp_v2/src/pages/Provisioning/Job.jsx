import { useEffect, useState } from 'react'
import { Group, Loader, Progress, Stack, Text } from '@mantine/core'
import { ChevronDown, ChevronRight, CircleCheck, ExternalLink, Info, TriangleAlert, X } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import FormFooter, { FORM_FOOTER_CLEARANCE } from '@/components/FormFooter'
import Table from '@/components/Table'
import Tooltip from '@/components/Tooltip'
import PlainText from '@/features/SessionDetails/viewers/exec/PlainText'
import { formatDuration } from '@/pages/Workflows/helpers'
import ScreenHeader from './components/ScreenHeader'
import { jobBadge, jobSummary, jobView, STATUS } from './planJob'
import { plural } from './resources'
import { useProvisioningStore } from './store'

const STATUS_BADGE = {
  [STATUS.PENDING]: { variant: 'inactive', label: 'Pending' },
  [STATUS.PLANNING]: { variant: 'inactive', label: 'Planning', running: true },
  [STATUS.READY]: { variant: 'warning', label: 'Plan ready' },
  [STATUS.IN_SYNC]: { variant: 'active', label: 'In sync' },
  [STATUS.APPLYING]: { variant: 'inactive', label: 'Applying', running: true },
  [STATUS.APPLIED]: { variant: 'active', label: 'Applied' },
  [STATUS.SKIPPED]: { variant: 'inactive', label: 'Skipped' },
  [STATUS.FAILED]: { variant: 'danger', label: 'Failed' },
  [STATUS.CANCELLED]: { variant: 'inactive', label: 'Cancelled' },
}

const COLUMNS = [
  { key: 'toggle', label: 'Session', width: 'max-content', labelHidden: true, control: 'toggle' },
  { key: 'resource', label: 'Resource', width: 'minmax(0, 1.5fr)' },
  { key: 'role', label: 'Role', width: 'minmax(0, 2fr)' },
  { key: 'status', label: 'Status', width: '130px' },
  { key: 'action', label: 'Actions', width: '140px', align: 'end', labelHidden: true },
]

function SessionPanel({ id, sid }) {
  const output = useProvisioningStore((s) => s.outputs[sid])
  const fetchOutput = useProvisioningStore((s) => s.fetchOutput)

  useEffect(() => {
    fetchOutput(sid)
  }, [fetchOutput, sid])

  let content = <Text c="dimmed">Loading the Session…</Text>
  if (output?.status === 'error') {
    content = <Text c="red">{`Failed to load the Session. ${output.error}`}</Text>
  } else if (output?.status === 'ready') {
    content = output.text ? <PlainText output={output.text} /> : <Text c="dimmed">The Session has no output.</Text>
  }

  return (
    <Table.Panel id={id}>
      <Stack gap="md">
        <Group justify="space-between">
          <Text size="sm" c="dimmed">
            {output?.durationMs ? `Ran for ${formatDuration(output.durationMs)}` : `Session ${sid}`}
          </Text>
          <Button
            component="a"
            href={`/sessions/${encodeURIComponent(sid)}`}
            target="_blank"
            rel="noopener noreferrer"
            variant="outline-gray"
            size="sm"
            rightSection={<ExternalLink size={14} />}
          >
            Open full Session
          </Button>
        </Group>
        {content}
      </Stack>
    </Table.Panel>
  )
}

function RoleActions({ item, busy }) {
  const applyRole = useProvisioningStore((s) => s.applyRole)
  const retryPlan = useProvisioningStore((s) => s.retryPlan)
  const cancelRole = useProvisioningStore((s) => s.cancelRole)
  const cancelable = item.status === STATUS.PENDING || item.status === STATUS.READY
  return (
    <Group gap="xs" justify="flex-end" wrap="nowrap">
      {item.status === STATUS.READY && (
        <Button variant="secondary" size="sm" disabled={busy} onClick={() => applyRole(item.key)}>
          Apply
        </Button>
      )}
      {item.status === STATUS.FAILED && (
        <Button variant="secondary" size="sm" disabled={busy} onClick={() => retryPlan(item.key)}>
          Retry
        </Button>
      )}
      {cancelable && (
        <Tooltip label="Cancel this role">
          <ActionIcon
            variant="subtle"
            color="gray"
            aria-label={`Cancel ${item.role} on ${item.resourceName}`}
            onClick={() => cancelRole(item.key)}
          >
            <X size={16} />
          </ActionIcon>
        </Tooltip>
      )}
    </Group>
  )
}

function RoleRow({ item, view }) {
  const [open, setOpen] = useState(false)
  // The Agent may still write to a Session while an apply runs.
  const readable = Boolean(item.sid) && !view.applying
  const expanded = open && readable
  const panelId = `provisioning-session-${item.key}`
  const badge = STATUS_BADGE[item.status] ?? { variant: 'inactive', label: item.status }
  const name = `${item.roleName || item.role} on ${item.resourceName}`

  return (
    <>
      <Table.Row>
        <Table.Cell column="toggle">
          {readable && (
            <Tooltip label={expanded ? 'Hide Session' : 'View Session'}>
              <ActionIcon
                variant="subtle"
                aria-label={`${expanded ? 'Hide' : 'View'} the Session of ${name}`}
                aria-expanded={expanded}
                aria-controls={panelId}
                onClick={() => setOpen(!open)}
              >
                {expanded ? <ChevronDown size={16} /> : <ChevronRight size={16} />}
              </ActionIcon>
            </Tooltip>
          )}
        </Table.Cell>
        <Table.Cell column="resource">
          <Text fw={600} truncate title={item.resourceName}>
            {item.resourceName}
          </Text>
        </Table.Cell>
        <Table.Cell column="role">
          <Stack gap={4}>
            <Text ff="monospace">{item.roleName || item.role}</Text>
            <Group gap="xs">
              {(item.type === 'external' ? [`inherits ${item.sourceRole}`] : item.scopes).map((scope) => (
                <Badge key={scope} tag variant="light" color="gray">
                  {scope}
                </Badge>
              ))}
            </Group>
            {item.status === STATUS.FAILED && item.message && (
              <Text size="xs" c="red">
                {item.message}
              </Text>
            )}
          </Stack>
        </Table.Cell>
        <Table.Cell column="status">
          <Badge variant={badge.variant} icon={badge.running ? <Loader size={10} /> : undefined}>
            {badge.label}
          </Badge>
        </Table.Cell>
        <Table.Cell column="action">
          <RoleActions item={item} busy={view.applying} />
        </Table.Cell>
      </Table.Row>
      {expanded && <SessionPanel id={panelId} sid={item.sid} />}
    </>
  )
}

function Notes({ view }) {
  if (view.busy) return null
  const notes = [
    view.ready > 0 && [Info, 'info', `The plan is complete. ${plural(view.ready, 'role')} ready to apply.`],
    view.done && view.failed > 0 && [TriangleAlert, 'warning', `${plural(view.failed, 'role')} failed. Retry to plan again.`],
    view.done &&
      !view.failed &&
      !view.cancelled && [CircleCheck, 'info', `${plural(view.total, 'role')} in sync.`],
    view.cancelled > 0 && [Info, 'neutral', `${plural(view.cancelled, 'role')} cancelled.`],
  ].filter(Boolean)
  return notes.map(([icon, tone, text]) => (
    <Callout key={text} icon={icon} tone={tone}>
      <Text size="sm">{text}</Text>
    </Callout>
  ))
}

export default function Job({ onBack }) {
  const job = useProvisioningStore((s) => s.job)
  const applyAll = useProvisioningStore((s) => s.applyAll)
  const cancelPlanning = useProvisioningStore((s) => s.cancelPlanning)
  const cancelApplying = useProvisioningStore((s) => s.cancelApplying)
  const clearJob = useProvisioningStore((s) => s.clearJob)
  const view = jobView(job)
  const badge = jobBadge(view)

  const finish = () => {
    clearJob()
    onBack()
  }

  return (
    <Stack gap="xl" pb={FORM_FOOTER_CLEARANCE}>
      <ScreenHeader
        title="Role provisioning"
        badge={<Badge variant={badge.variant}>{badge.label}</Badge>}
        description={jobSummary(view)}
        onBack={onBack}
      />
      <Progress
        value={view.progress}
        color={view.busy ? undefined : view.failed ? 'amber' : 'green'}
        aria-label="Job progress"
      />
      <Notes view={view} />
      <Table columns={COLUMNS} aria-label="Roles">
        {view.items.map((item) => (
          <RoleRow key={item.key} item={item} view={view} />
        ))}
      </Table>

      <FormFooter
        left={
          <Button variant="subtle" onClick={onBack}>
            {view.busy ? 'Run in background' : 'Back to Provisioning Hub'}
          </Button>
        }
      >
        {job?.planning && (
          <Button variant="danger-light" onClick={cancelPlanning}>
            Cancel planning
          </Button>
        )}
        {job?.applying && (
          <Button variant="danger-light" onClick={cancelApplying}>
            Cancel applying
          </Button>
        )}
        {!view.busy && view.ready > 0 && (
          <Button onClick={applyAll}>{`Apply ${plural(view.ready, 'role')}`}</Button>
        )}
        {view.done && <Button onClick={finish}>{view.failed ? 'Dismiss results' : 'Done'}</Button>}
      </FormFooter>
    </Stack>
  )
}
