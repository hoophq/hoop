import { Stack } from '@mantine/core'
import Checkbox from '@/components/Checkbox'
import Select from '@/components/Select'
import TextInput from '@/components/TextInput'
import SimpleTable from '@/components/SimpleTable'
import RuleTableControls from '@/components/RuleTableControls'
import { makeRowOps } from '@/utils/rowOps'
import {
  CONNECTION_TAG_PREFIX,
  createEmptyMappingRow,
  isConnectionTagRule,
} from '../../helpers'

// Renders only the mapping rules bound to resource-role tags; the remaining
// rules of the same shared array are rendered by AutomatedMappingTable.
export default function PresetMappingTable({
  rows,
  setRows,
  selectMode,
  setSelectMode,
  tagOptions,
  freeLicense,
}) {
  const ops = makeRowOps({
    rows,
    setRows,
    factory: createEmptyMappingRow,
    filterFn: isConnectionTagRule,
  })

  const firstTagValue = tagOptions[0]?.value ?? CONNECTION_TAG_PREFIX
  const addPresetRule = () =>
    ops.addRow((row) => ({ ...row, type: 'preset', value: firstTagValue }))

  return (
    <Stack gap="md">
      <SimpleTable legacyStandalone>
        <SimpleTable.Thead>
          <SimpleTable.Tr>
            {selectMode && <SimpleTable.Th w={40} />}
            <SimpleTable.Th>Tag</SimpleTable.Th>
            <SimpleTable.Th>Jira Field</SimpleTable.Th>
            <SimpleTable.Th>Description (Optional)</SimpleTable.Th>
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
                <Select
                  placeholder="Select tag"
                  data={tagOptions}
                  value={row.value || null}
                  onChange={(v) => ops.patchRow(row.id, { value: v || '' })}
                  comboboxProps={{ withinPortal: true }}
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
              <SimpleTable.Td>
                <TextInput
                  placeholder="e.g. Environment"
                  value={row.description}
                  onChange={(e) =>
                    ops.patchRow(row.id, { description: e.currentTarget.value })
                  }
                />
              </SimpleTable.Td>
            </SimpleTable.Tr>
          ))}
        </SimpleTable.Tbody>
      </SimpleTable>

      <RuleTableControls
        onAdd={addPresetRule}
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
