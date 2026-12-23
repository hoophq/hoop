import { useState } from 'react'
import { Group, Progress, Stack, Text } from '@mantine/core'
import { CircleCheck, TriangleAlert } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import Modal from '@/components/Modal'
import Pagination from '@/components/Pagination'
import Table from '@/components/Table'
import CsvDropZone from '../components/CsvDropZone'
import Failures from '../components/Failures'
import { classifyImportRows, IMPORT_COLUMNS, isImportable } from '../csv'
import { PAGE_SIZE, plural } from '../resources'
import { useProvisioningStore } from '../store'

const STATUS = {
  new: { variant: 'active', label: 'New' },
  update: { variant: 'warning', label: 'Update' },
  unchanged: { variant: 'inactive', label: 'Unchanged' },
  error: { variant: 'danger', label: 'Error' },
}

const COLUMNS = [
  { key: 'line', label: 'Row', width: 'max-content' },
  { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
  { key: 'type', label: 'Type' },
  { key: 'host', label: 'Host', width: 'minmax(0, 2fr)' },
  { key: 'status', label: 'Status', width: '140px' },
]

function Preview({ rows }) {
  const [page, setPage] = useState(1)
  const pages = Math.ceil(rows.length / PAGE_SIZE)
  return (
    <>
      <Table columns={COLUMNS} aria-label="Rows of the file">
        {rows.slice((page - 1) * PAGE_SIZE, page * PAGE_SIZE).map((row) => (
          <Table.Row key={row.line}>
            <Table.Cell column="line">{row.line}</Table.Cell>
            <Table.Cell column="name">
              <Stack gap={2}>
                <Text fw={600} truncate>
                  {row.name || 'No name'}
                </Text>
                {row.error && (
                  <Text size="xs" c="red">
                    {row.error}
                  </Text>
                )}
                {row.diff?.map(({ field, from, to }) => (
                  <Text key={field} size="xs" c="dimmed">
                    {`${field}: ${from || 'empty'} → ${to}`}
                  </Text>
                ))}
              </Stack>
            </Table.Cell>
            <Table.Cell column="type">{row.type}</Table.Cell>
            <Table.Cell column="host">
              <Text ff="monospace" truncate>
                {row.port ? `${row.host}:${row.port}` : row.host}
              </Text>
            </Table.Cell>
            <Table.Cell column="status">
              <Badge variant={STATUS[row.status].variant} fullLabel>{STATUS[row.status].label}</Badge>
            </Table.Cell>
          </Table.Row>
        ))}
      </Table>
      {pages > 1 && (
        <Group justify="center">
          <Pagination total={pages} value={page} onChange={setPage} />
        </Group>
      )}
    </>
  )
}

function Results({ rows, results }) {
  const saved = (status) => results.filter((r) => r.ok && r.item.status === status).length
  const errors = rows.filter((r) => r.status === 'error').length
  const failed = results.filter((r) => !r.ok).length
  const counts = [
    [saved('new'), 'created'],
    [saved('update'), 'updated'],
    [rows.filter((r) => r.status === 'unchanged').length, 'unchanged'],
    [errors, 'skipped with an error'],
    [failed, 'failed'],
  ].filter(([n]) => n > 0)
  const ok = !errors && !failed
  return (
    <>
      <Callout icon={ok ? CircleCheck : TriangleAlert} tone={ok ? 'info' : 'warning'}>
        <Text size="sm" fw={600}>
          Import complete
        </Text>
        <Text size="sm">{counts.map(([n, label]) => `${n} ${label}`).join(' · ')}</Text>
      </Callout>
      <Failures results={results} />
    </>
  )
}

export default function ImportModal({ onClose }) {
  const resources = useProvisioningStore((s) => s.resources)
  const importRows = useProvisioningStore((s) => s.importRows)
  const [file, setFile] = useState(null)
  const [done, setDone] = useState(null)
  const [results, setResults] = useState(null)

  const rows = file?.rows ?? []
  const queue = rows.filter(isImportable)
  const count = (status) => rows.filter((r) => r.status === status).length
  const importing = done !== null && !results

  const restart = () => {
    setFile(null)
    setDone(null)
    setResults(null)
  }
  const run = async () => {
    setDone(0)
    setResults(await importRows(queue, setDone))
  }

  let body
  if (!file) {
    body = (
      <CsvDropZone
        columns={IMPORT_COLUMNS}
        hint="Only PostgreSQL is supported. A row whose name is already in the catalog updates that Resource."
        onRows={(raw, name) => setFile({ name, rows: classifyImportRows(raw, resources) })}
      />
    )
  } else if (results) {
    body = (
      <>
        <Results rows={rows} results={results} />
        <Group justify="flex-end">
          <Button variant="subtle" onClick={restart}>
            Import another file
          </Button>
          <Button onClick={onClose}>View inventory</Button>
        </Group>
      </>
    )
  } else if (importing) {
    body = (
      <Stack gap="sm" py="xl">
        <Text size="sm" fw={600}>{`Imported ${done} of ${plural(queue.length, 'row')}`}</Text>
        <Progress value={(done / queue.length) * 100} aria-label="Import progress" />
        <Text size="sm" c="dimmed">
          Keep this window open until the import ends.
        </Text>
      </Stack>
    )
  } else {
    body = (
      <>
        <Group justify="space-between">
          <Group gap="xs">
            <Text size="sm" fw={600}>
              {file.name}
            </Text>
            {Object.entries(STATUS).map(
              ([status, { variant, label }]) =>
                count(status) > 0 && (
                  <Badge key={status} variant={variant}>
                    {`${count(status)} ${label}`}
                  </Badge>
                ),
            )}
          </Group>
          <Button variant="subtle" size="sm" onClick={restart}>
            Choose another file
          </Button>
        </Group>
        {count('error') > 0 && (
          <Callout icon={TriangleAlert} tone="warning">
            <Text size="sm">{`${plural(count('error'), 'row')} will be skipped. Fix the file and import it again to add them.`}</Text>
          </Callout>
        )}
        <Preview rows={rows} />
        <Group justify="flex-end">
          <Button variant="subtle" onClick={onClose}>
            Cancel
          </Button>
          <Button disabled={!queue.length} onClick={run}>
            {`Import ${plural(queue.length, 'row')}`}
          </Button>
        </Group>
      </>
    )
  }

  return (
    <Modal
      opened
      onClose={() => !importing && onClose()}
      withCloseButton={!importing}
      title="Import Resources"
      size="xl"
    >
      <Stack gap="md">{body}</Stack>
    </Modal>
  )
}
