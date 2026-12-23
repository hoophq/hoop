import { useState } from 'react'
import { Group, Stack, Text, Title } from '@mantine/core'
import { Download, TriangleAlert } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import Checkbox from '@/components/Checkbox'
import FormFooter, { FORM_FOOTER_CLEARANCE } from '@/components/FormFooter'
import Table from '@/components/Table'
import { downloadCSV, toCSV } from '@/utils/csv'
import CsvDropZone from './components/CsvDropZone'
import ScreenHeader from './components/ScreenHeader'
import { classifyRoleRows, ROLE_COLUMNS, rolesToPlan } from './csv'
import { plural } from './resources'

const STATUS = {
  conflict: { variant: 'warning', label: 'Conflict' },
  valid: { variant: 'active', label: 'Valid' },
  duplicate: { variant: 'inactive', label: 'Duplicate' },
  invalid: { variant: 'danger', label: 'Invalid' },
  notSelected: { variant: 'inactive', label: 'Not selected' },
}

const COLUMNS = [
  { key: 'pick', label: 'Keep', width: 'max-content', labelHidden: true, control: 'checkbox' },
  { key: 'line', label: 'Row', width: 'max-content' },
  { key: 'resource', label: 'Resource', width: 'minmax(0, 1.5fr)' },
  { key: 'role', label: 'Role' },
  { key: 'grants', label: 'Grants', width: 'minmax(0, 2fr)' },
  { key: 'status', label: 'Status', width: '150px' },
]

function RoleRow({ row, status, picked, onPick }) {
  return (
    <Table.Row selected={picked} onClick={onPick}>
      <Table.Cell column="pick">
        {onPick && (
          <Checkbox aria-label={`Keep row ${row.line} of ${row.resourceName}`} checked={picked} onChange={onPick} />
        )}
      </Table.Cell>
      <Table.Cell column="line">{row.line}</Table.Cell>
      <Table.Cell column="resource">
        <Stack gap={2}>
          <Text fw={600} truncate>
            {row.resourceName || 'No resource_name'}
          </Text>
          {row.error && (
            <Text size="xs" c="red">
              {row.error}
            </Text>
          )}
        </Stack>
      </Table.Cell>
      <Table.Cell column="role">{[row.type, row.role].filter(Boolean).join(' / ')}</Table.Cell>
      <Table.Cell column="grants">
        <Stack gap={2}>
          {row.scopes && <Text ff="monospace">{row.scopes}</Text>}
          {row.permissions && (
            <Text size="xs" c="dimmed">
              {row.permissions}
            </Text>
          )}
          {row.sourceRole && <Text ff="monospace">{`inherits ${row.sourceRole}`}</Text>}
        </Stack>
      </Table.Cell>
      <Table.Cell column="status">
        <Badge variant={STATUS[status].variant} fullLabel>{STATUS[status].label}</Badge>
      </Table.Cell>
    </Table.Row>
  )
}

function Preview({ parsed, picks, onPick }) {
  const groups = [
    ['valid', parsed.valid],
    ['duplicate', parsed.duplicates],
    ['invalid', parsed.invalid],
    ['notSelected', parsed.notSelected],
  ]
  return (
    <Table columns={COLUMNS} aria-label="Roles in the file">
      {parsed.conflicts.flatMap(({ id, rows }) =>
        rows.map((row) => (
          <RoleRow
            key={row.line}
            row={row}
            status="conflict"
            picked={picks[id] === row.line}
            onPick={() => onPick(id, row.line)}
          />
        )),
      )}
      {groups.flatMap(([status, rows]) => rows.map((row) => <RoleRow key={row.line} row={row} status={status} />))}
    </Table>
  )
}

function NameBadges({ resources }) {
  return (
    <Group gap="xs">
      {resources.map((r) => (
        <Badge key={r.id} tag variant="light" color="gray">
          {r.name}
        </Badge>
      ))}
    </Group>
  )
}

export default function Roles({ resources, onBack, onProvision }) {
  const [parsed, setParsed] = useState(null)
  const [picks, setPicks] = useState({})
  const sorted = [...resources].sort((a, b) => a.name.localeCompare(b.name))

  const roles = parsed ? rolesToPlan(parsed, picks, resources) : []
  const unresolved = parsed ? parsed.conflicts.filter(({ id }) => picks[id] == null).length : 0

  const load = (raw) => {
    setParsed(classifyRoleRows(raw, resources))
    setPicks({})
  }
  const downloadTemplate = () =>
    downloadCSV('hoop-roles-template.csv', toCSV(ROLE_COLUMNS, sorted.map((r) => [r.name, '', '', '', '', ''])))

  let footer = 'Choose a CSV file to continue'
  if (parsed) {
    footer = unresolved
      ? `${plural(unresolved, 'conflict')} to resolve`
      : `${roles.length} of ${plural(parsed.total, 'row')} will be provisioned`
  }

  return (
    <Stack gap="xl" pb={FORM_FOOTER_CLEARANCE}>
      <ScreenHeader
        title="Provision roles"
        description={`Define the database roles of ${plural(resources.length, 'Resource')} in a CSV file, then review the plan before it runs.`}
        onBack={onBack}
      />

      {!parsed && (
        <>
          <CsvDropZone
            columns={ROLE_COLUMNS}
            hint="Managed roles need scopes and permissions. External roles need source_role."
            onRows={load}
          />
          <Stack gap="sm">
            <Group justify="space-between">
              <Title order={2}>Selected Resources</Title>
              <Button variant="secondary" size="sm" leftSection={<Download size={14} />} onClick={downloadTemplate}>
                Download template
              </Button>
            </Group>
            <Text size="sm" c="dimmed">
              Use these names in the resource_name column.
            </Text>
            <NameBadges resources={sorted} />
          </Stack>
        </>
      )}

      {parsed && (
        <>
          <Group justify="space-between">
            <Text size="sm" fw={600}>{`${plural(parsed.total, 'row')} in the file`}</Text>
            <Button variant="subtle" size="sm" onClick={() => setParsed(null)}>
              Choose another file
            </Button>
          </Group>
          {parsed.conflicts.length > 0 && (
            <Callout icon={TriangleAlert} tone="warning">
              <Text size="sm">
                Some rows define the same role of a Resource in different ways. Select the row to keep for each one.
              </Text>
            </Callout>
          )}
          {parsed.invalid.length > 0 && (
            <Callout icon={TriangleAlert} tone="warning">
              <Text size="sm">{`${plural(parsed.invalid.length, 'invalid row')} will be skipped.`}</Text>
            </Callout>
          )}
          <Preview parsed={parsed} picks={picks} onPick={(id, line) => setPicks((p) => ({ ...p, [id]: line }))} />
          {parsed.withoutRows.length > 0 && (
            <Stack gap="sm">
              <Text size="sm" c="dimmed">
                {`${plural(parsed.withoutRows.length, 'selected Resource')} without a row in the file`}
              </Text>
              <NameBadges resources={parsed.withoutRows} />
            </Stack>
          )}
        </>
      )}

      <FormFooter
        left={
          <Text size="sm" c="dimmed">
            {footer}
          </Text>
        }
      >
        <Button variant="subtle" onClick={onBack}>
          Cancel
        </Button>
        <Button disabled={!roles.length || unresolved > 0} onClick={() => onProvision(roles)}>
          {`Plan ${plural(roles.length, 'role')}`}
        </Button>
      </FormFooter>
    </Stack>
  )
}
