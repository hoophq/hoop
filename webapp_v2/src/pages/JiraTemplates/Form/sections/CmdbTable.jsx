import { Stack } from '@mantine/core'
import Checkbox from '@/components/Checkbox'
import Select from '@/components/Select'
import TextInput from '@/components/TextInput'
import SimpleTable from '@/components/SimpleTable'
import RuleTableControls from '@/components/RuleTableControls'
import { makeRowOps } from '@/utils/rowOps'
import { REQUIRED_OPTIONS, createEmptyCmdbRow } from '../../helpers'
import CmdbAssetPicker from './CmdbAssetPicker'

export default function CmdbTable({
  rows,
  setRows,
  selectMode,
  setSelectMode,
  freeLicense,
}) {
  const ops = makeRowOps({ rows, setRows, factory: createEmptyCmdbRow })

  return (
    <Stack gap="md">
      <SimpleTable legacyStandalone>
        <SimpleTable.Thead>
          <SimpleTable.Tr>
            {selectMode && <SimpleTable.Th w={40} />}
            <SimpleTable.Th>Label</SimpleTable.Th>
            <SimpleTable.Th>Jira Field</SimpleTable.Th>
            <SimpleTable.Th>Value</SimpleTable.Th>
            <SimpleTable.Th>Object Schema ID (Optional)</SimpleTable.Th>
            <SimpleTable.Th>Object Type ID</SimpleTable.Th>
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
              <SimpleTable.Td>
                {row.jira_object_type ? (
                  <CmdbAssetPicker
                    row={row}
                    onPatch={(patch) => ops.patchRow(row.id, patch)}
                  />
                ) : (
                  <TextInput
                    placeholder="e.g. value_123"
                    value={row.value}
                    onChange={(e) =>
                      ops.patchRow(row.id, { value: e.currentTarget.value })
                    }
                  />
                )}
              </SimpleTable.Td>
              <SimpleTable.Td>
                <TextInput
                  placeholder="e.g. 9"
                  value={row.jira_object_schema_id}
                  onChange={(e) =>
                    ops.patchRow(row.id, {
                      jira_object_schema_id: e.currentTarget.value,
                    })
                  }
                />
              </SimpleTable.Td>
              <SimpleTable.Td>
                <TextInput
                  placeholder="e.g. 13"
                  value={row.jira_object_type}
                  onChange={(e) =>
                    ops.patchRow(row.id, { jira_object_type: e.currentTarget.value })
                  }
                />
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
