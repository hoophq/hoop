import { useState } from 'react'
import { Box, Group, Input, Progress, Stack, Text } from '@mantine/core'
import { CircleCheck, TriangleAlert } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import FormFooter, { FORM_FOOTER_CLEARANCE } from '@/components/FormFooter'
import PasswordInput from '@/components/PasswordInput'
import SegmentedControl from '@/components/SegmentedControl'
import Table from '@/components/Table'
import TextInput from '@/components/TextInput'
import { isChange, maskPassword, valuesFromCsv } from '../csv'
import { plural } from '../resources'
import CsvDropZone from './CsvDropZone'
import Failures from './Failures'
import ScreenHeader from './ScreenHeader'

const NOT_IN_CSV = 'not-in-csv'

const STATUS = {
  added: { variant: 'active', label: 'Added' },
  updated: { variant: 'active', label: 'Updated' },
  incomplete: { variant: 'warning', label: 'Incomplete' },
  unchanged: { variant: 'inactive', label: 'Unchanged' },
  [NOT_IN_CSV]: { variant: 'inactive', label: 'Not in CSV' },
}
const ORDER = Object.keys(STATUS)

function EditTable({ resources, fields, values, onChange }) {
  const columns = [
    { key: 'name', label: 'Resource' },
    ...fields.map(({ key, label }) => ({ key, label, width: 'minmax(0, 1.5fr)' })),
  ]
  return (
    <Table columns={columns} aria-label="Selected Resources">
      {resources.map((r) => (
        <Table.Row key={r.id}>
          <Table.Cell column="name">
            <Text fw={600} truncate title={r.name}>
              {r.name}
            </Text>
          </Table.Cell>
          {fields.map(({ key, label, secret }) => {
            const Field = secret ? PasswordInput : TextInput
            return (
              <Table.Cell key={key} column={key}>
                <Field
                  w="100%"
                  aria-label={`${label} of ${r.name}`}
                  autoComplete={secret ? 'new-password' : 'off'}
                  value={values[r.id][key]}
                  onChange={(e) => onChange(r.id, key, e.currentTarget.value)}
                />
              </Table.Cell>
            )
          })}
        </Table.Row>
      ))}
    </Table>
  )
}

function CsvPreview({ rows, fields, unmatched, matched, onClear }) {
  const columns = [
    { key: 'name', label: 'Resource' },
    ...fields.map(({ key, label }) => ({ key, label })),
    { key: 'status', label: 'Status', width: '140px' },
  ]
  const count = (status) => rows.filter((r) => r.status === status).length
  const sorted = [...rows].sort((a, b) => ORDER.indexOf(a.status) - ORDER.indexOf(b.status))
  return (
    <Stack gap="md">
      <Group justify="space-between">
        <Group gap="xs">
          {ORDER.map(
            (status) =>
              count(status) > 0 && (
                <Badge key={status} variant={STATUS[status].variant}>
                  {`${count(status)} ${STATUS[status].label}`}
                </Badge>
              ),
          )}
          {unmatched > 0 && (
            <Text size="sm" c="dimmed">{`${plural(unmatched, 'CSV row')} did not match`}</Text>
          )}
        </Group>
        <Button variant="subtle" size="sm" onClick={onClear}>
          Remove file
        </Button>
      </Group>
      {!matched && (
        <Callout icon={TriangleAlert} tone="warning">
          <Text size="sm">
            No CSV row matches the selected Resources. Check that the name column has the Resource names.
          </Text>
        </Callout>
      )}
      <Table columns={columns} aria-label="Changes from the file">
        {sorted.map(({ resource, values, status }) => (
          <Table.Row key={resource.id}>
            <Table.Cell column="name">
              <Text fw={600} truncate title={resource.name}>
                {resource.name}
              </Text>
            </Table.Cell>
            {fields.map(({ key, secret }) => (
              <Table.Cell key={key} column={key}>
                <Text ff="monospace" truncate>
                  {status === NOT_IN_CSV ? '' : secret ? maskPassword(values[key]) : values[key]}
                </Text>
              </Table.Cell>
            ))}
            <Table.Cell column="status">
              <Badge variant={STATUS[status].variant} fullLabel>{STATUS[status].label}</Badge>
            </Table.Cell>
          </Table.Row>
        ))}
      </Table>
    </Stack>
  )
}

/**
 * Edits the same fields of many Resources, by hand or from a CSV, then saves
 * the changed ones.
 *
 * fields:   [{ key, label, csv, secret }]; `csv` is the column of the file.
 * initialOf(resource) → values; statusOf(resource, values, initial) → a STATUS key.
 * onSave(queue, onProgress) resolves to the store's results.
 */
export default function BulkEditor({
  title,
  description,
  resources,
  fields,
  initialOf,
  statusOf,
  initialMode = 'manual',
  settings,
  canSave = true,
  onSave,
  onBack,
  next,
}) {
  const [initial] = useState(() => Object.fromEntries(resources.map((r) => [r.id, initialOf(r)])))
  const [mode, setMode] = useState(initialMode)
  const [values, setValues] = useState(initial)
  const [csv, setCsv] = useState(null)
  const [done, setDone] = useState(null)
  const [results, setResults] = useState(null)

  const saving = done !== null && !results
  const rows = resources.map((resource) => {
    const current = values[resource.id]
    const absent = csv && !csv.ids.has(resource.id)
    return {
      resource,
      values: current,
      status: absent ? NOT_IN_CSV : statusOf(resource, current, initial[resource.id]),
    }
  })
  const queue = rows.filter((r) => isChange(r.status)).map((r) => ({ name: r.resource.name, values: r.values }))

  const clearCsv = () => {
    setCsv(null)
    setValues(initial)
  }
  const changeMode = (value) => {
    if (csv) clearCsv()
    setMode(value)
  }
  const loadCsv = (raw) => {
    const { values: fromCsv, unmatched } = valuesFromCsv(raw, resources, fields)
    setCsv({ ids: new Set(Object.keys(fromCsv)), unmatched })
    setValues({ ...initial, ...fromCsv })
  }
  const save = async () => {
    setDone(0)
    setResults(await onSave(queue, setDone))
  }

  if (results) {
    const saved = results.filter((r) => r.ok).length
    return (
      <Stack gap="xl">
        <ScreenHeader title={title} description={description} onBack={onBack} />
        {saved > 0 && (
          <Callout icon={CircleCheck} tone="info">
            <Text size="sm" fw={600}>{`${plural(saved, 'Resource')} updated`}</Text>
          </Callout>
        )}
        <Failures results={results} />
        <Group>
          {next && saved > 0 && <Button onClick={next.onClick}>{next.label}</Button>}
          <Button variant="secondary" onClick={onBack}>
            View inventory
          </Button>
        </Group>
      </Stack>
    )
  }

  return (
    <Stack gap="xl" pb={FORM_FOOTER_CLEARANCE}>
      <ScreenHeader title={title} description={description} disabled={saving} onBack={onBack} />
      <Group align="flex-end" gap="lg">
        {settings}
        <Input.Wrapper label="Input method">
          <Box>
            <SegmentedControl
              aria-label="Input method"
              value={mode}
              onChange={changeMode}
              disabled={saving}
              data={[
                { value: 'manual', label: 'Enter manually' },
                { value: 'csv', label: 'Import from CSV' },
              ]}
            />
          </Box>
        </Input.Wrapper>
      </Group>

      {mode === 'manual' && (
        <EditTable
          resources={resources}
          fields={fields}
          values={values}
          onChange={(id, key, value) => setValues((v) => ({ ...v, [id]: { ...v[id], [key]: value } }))}
        />
      )}
      {mode === 'csv' && !csv && <CsvDropZone columns={['name', ...fields.map((f) => f.csv)]} onRows={loadCsv} />}
      {mode === 'csv' && csv && (
        <CsvPreview
          rows={rows}
          fields={fields}
          unmatched={csv.unmatched}
          matched={csv.ids.size > 0}
          onClear={clearCsv}
        />
      )}

      <FormFooter
        left={
          saving ? (
            <Stack gap={4} flex={1} maw={400}>
              <Text size="sm">{`Saved ${done} of ${plural(queue.length, 'Resource')}`}</Text>
              <Progress value={(done / queue.length) * 100} aria-label="Save progress" />
            </Stack>
          ) : (
            <Text size="sm" c="dimmed">
              {queue.length ? `${queue.length} of ${plural(resources.length, 'Resource')} changed` : 'No changes'}
            </Text>
          )
        }
      >
        <Button variant="subtle" onClick={onBack} disabled={saving}>
          Cancel
        </Button>
        <Button onClick={save} loading={saving} disabled={!queue.length || !canSave}>
          {`Apply ${plural(queue.length, 'change')}`}
        </Button>
      </FormFooter>
    </Stack>
  )
}
