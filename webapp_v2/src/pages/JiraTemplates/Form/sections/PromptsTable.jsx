import { Stack } from '@mantine/core'
import Checkbox from '@/components/Checkbox'
import Select from '@/components/Select'
import TextInput from '@/components/TextInput'
import TagsInput from '@/components/TagsInput'
import SimpleTable from '@/components/SimpleTable'
import RuleTableControls from '@/components/RuleTableControls'
import { makeRowOps } from '@/utils/rowOps'
import {
  FIELD_TYPE_OPTIONS,
  REQUIRED_OPTIONS,
  createEmptyPromptRow,
} from '../../helpers'

export default function PromptsTable({
  rows,
  setRows,
  selectMode,
  setSelectMode,
  freeLicense,
}) {
  const ops = makeRowOps({ rows, setRows, factory: createEmptyPromptRow })

  return (
    <Stack gap="md">
      <SimpleTable legacyStandalone>
        <SimpleTable.Thead>
          <SimpleTable.Tr>
            {selectMode && <SimpleTable.Th w={40} />}
            <SimpleTable.Th>Label</SimpleTable.Th>
            <SimpleTable.Th>Jira Field</SimpleTable.Th>
            <SimpleTable.Th>Type</SimpleTable.Th>
            <SimpleTable.Th>Description (Optional)</SimpleTable.Th>
            <SimpleTable.Th w={100}>Required</SimpleTable.Th>
          </SimpleTable.Tr>
        </SimpleTable.Thead>
        <SimpleTable.Tbody>
          {ops.visible.map((row) => (
            <SimpleTable.Tr key={row.id}>
              {selectMode && (
                <SimpleTable.Td>
                  <Checkbox
                    checked={!!row.selected}
                    onChange={() => ops.toggleSelect(row.id)}
                    aria-label="Select rule"
                  />
                </SimpleTable.Td>
              )}
              <SimpleTable.Td>
                <TextInput
                  placeholder="e.g. Employee ID"
                  value={row.label}
                  onChange={(e) =>
                    ops.patchRow(row.id, { label: e.currentTarget.value })
                  }
                />
              </SimpleTable.Td>
              <SimpleTable.Td>
                <TextInput
                  placeholder="e.g. customfield_0410"
                  value={row.jira_field}
                  onChange={(e) =>
                    ops.patchRow(row.id, { jira_field: e.currentTarget.value })
                  }
                />
              </SimpleTable.Td>
              <SimpleTable.Td w={row.field_type === 'select' ? 256 : undefined}>
                <Stack gap="xs">
                  <Select
                    placeholder="Select type"
                    data={FIELD_TYPE_OPTIONS}
                    value={row.field_type || null}
                    onChange={(v) => ops.patchRow(row.id, { field_type: v || '' })}
                    comboboxProps={{ withinPortal: true }}
                  />
                  {row.field_type === 'select' && (
                    <TagsInput
                      placeholder="Type an option and press Enter"
                      value={row.field_options}
                      onChange={(values) =>
                        ops.patchRow(row.id, { field_options: values })
                      }
                      aria-label="Select options"
                    />
                  )}
                </Stack>
              </SimpleTable.Td>
              <SimpleTable.Td>
                <TextInput
                  placeholder="e.g. customfield_0410"
                  value={row.description}
                  onChange={(e) =>
                    ops.patchRow(row.id, { description: e.currentTarget.value })
                  }
                />
              </SimpleTable.Td>
              <SimpleTable.Td>
                <Select
                  data={REQUIRED_OPTIONS}
                  value={String(row.required)}
                  onChange={(v) => ops.patchRow(row.id, { required: v === 'true' })}
                  comboboxProps={{ withinPortal: true }}
                  aria-label="Required"
                />
              </SimpleTable.Td>
            </SimpleTable.Tr>
          ))}
        </SimpleTable.Tbody>
      </SimpleTable>

      <RuleTableControls
        onAdd={() => ops.addRow()}
        selectMode={selectMode}
        onToggleSelectMode={() => setSelectMode((v) => !v)}
        allSelected={ops.allSelected}
        onToggleAll={ops.toggleAll}
        onDelete={ops.deleteSelected}
        disableNew={freeLicense && ops.visible.length >= 1}
      />
    </Stack>
  )
}
