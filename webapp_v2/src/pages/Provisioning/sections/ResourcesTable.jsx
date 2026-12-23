import { Group, Progress, Stack, Text } from '@mantine/core'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Checkbox from '@/components/Checkbox'
import Table from '@/components/Table'
import Tooltip from '@/components/Tooltip'
import { setupSteps, STAGE } from '../resources'

const columns = (header) => [
  { key: 'select', label: header, width: 'max-content', control: 'checkbox' },
  { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
  { key: 'type', label: 'Type' },
  { key: 'host', label: 'Host', width: 'minmax(0, 1.5fr)' },
  { key: 'admin', label: 'Admin account', width: 'minmax(0, 1.3fr)' },
  { key: 'progress', label: 'Setup progress', width: 'minmax(0, 1.3fr)' },
  { key: 'action', label: 'Action', width: '160px', align: 'end', labelHidden: true },
]

function SetupProgress({ stage }) {
  const steps = setupSteps(stage)
  const done = steps.filter((s) => s.state === 'complete').length
  return (
    <Stack gap={4}>
      <Progress.Root size="sm" aria-label={`${done} of ${steps.length} setup steps complete`}>
        {steps.map(({ label, state, color }) => (
          <Tooltip key={label} label={`${label}: ${state}`}>
            <Progress.Section value={100 / steps.length} color={color} aria-label={`${label}: ${state}`} />
          </Tooltip>
        ))}
      </Progress.Root>
      <Text size="xs" c="dimmed">{`${done} / ${steps.length}`}</Text>
    </Stack>
  )
}

function Action({ resource, onOpen }) {
  if (resource.stage === STAGE.READY) return <Badge variant="active">Configured</Badge>
  const admin = resource.stage === STAGE.NEEDS_ADMIN
  return (
    <Button variant="secondary" size="sm" onClick={() => onOpen(admin ? 'admin' : 'roles', [resource])}>
      {admin ? 'Set up admin' : 'Provision roles'}
    </Button>
  )
}

// `rows` is the page on screen; `visible` is every row that matches, on all pages.
export default function ResourcesTable({ rows, visible, selected, onSelected, onOpen }) {
  const chosen = visible.filter((r) => selected.has(r.id)).length
  const all = chosen === visible.length

  const toggle = (id) => {
    const next = new Set(selected)
    if (!next.delete(id)) next.add(id)
    onSelected(next)
  }
  const toggleAll = () => {
    const next = new Set(selected)
    for (const { id } of visible) {
      if (all) next.delete(id)
      else next.add(id)
    }
    onSelected(next)
  }

  const header = (
    <Checkbox
      aria-label="Select all Resources"
      checked={all}
      indeterminate={chosen > 0 && !all}
      onChange={toggleAll}
    />
  )

  return (
    <Table columns={columns(header)} aria-label="Resources">
      {rows.map((r) => (
        <Table.Row key={r.id} selected={selected.has(r.id)} onClick={() => toggle(r.id)}>
          <Table.Cell column="select">
            <Checkbox aria-label={`Select ${r.name}`} checked={selected.has(r.id)} onChange={() => toggle(r.id)} />
          </Table.Cell>
          <Table.Cell column="name">
            <Text fw={600} truncate title={r.name}>
              {r.name}
            </Text>
          </Table.Cell>
          <Table.Cell column="type">{r.dbType}</Table.Cell>
          <Table.Cell column="host">
            <Text ff="monospace" truncate title={r.address}>
              {r.address}
            </Text>
          </Table.Cell>
          <Table.Cell column="admin">
            <Text c={r.admin ? undefined : 'dimmed'} truncate>
              {r.admin || 'Not configured'}
            </Text>
          </Table.Cell>
          <Table.Cell column="progress">
            <SetupProgress stage={r.stage} />
          </Table.Cell>
          <Table.Cell column="action">
            <Group justify="flex-end">
              <Action resource={r} onOpen={onOpen} />
            </Group>
          </Table.Cell>
        </Table.Row>
      ))}
    </Table>
  )
}
