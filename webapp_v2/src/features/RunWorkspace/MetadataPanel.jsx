import { Group, SimpleGrid, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import Switch from '@/components/Switch'
import TextInput from '@/components/TextInput'
import classes from './RunWorkspace.module.css'

export default function MetadataPanel({ rows, draft, keep, onRowChange, onDraftChange, onAdd, onToggleKeep }) {
  const complete = Boolean(draft.key && draft.value)

  return (
    <Stack gap={0} h="100%" className={classes.metadata} component="aside" aria-label="Metadata">
      <Group className={classes.bar} px="md">
        <Text fw={700}>Metadata</Text>
      </Group>
      <Stack gap="md" p="md">
        <Switch label="Keep Metadata after running" checked={keep} onChange={onToggleKeep} />
        <SimpleGrid cols={2} spacing="xs" verticalSpacing="xs">
          {rows.map((row, index) => [
            <TextInput
              key={`k${index}`}
              aria-label={`Metadata name ${index + 1}`}
              placeholder="Name"
              value={row.key}
              onChange={(e) => onRowChange(index, 'key', e.currentTarget.value)}
            />,
            <TextInput
              key={`v${index}`}
              aria-label={`Metadata value ${index + 1}`}
              placeholder="Value"
              value={row.value}
              onChange={(e) => onRowChange(index, 'value', e.currentTarget.value)}
            />,
          ])}
          <TextInput
            aria-label="New metadata name"
            placeholder="Name"
            value={draft.key}
            onChange={(e) => onDraftChange('key', e.currentTarget.value)}
          />
          <TextInput
            aria-label="New metadata value"
            placeholder="Value"
            value={draft.value}
            onChange={(e) => onDraftChange('value', e.currentTarget.value)}
            onKeyDown={(e) => {
              if (e.key !== 'Enter' || !complete) return
              e.preventDefault()
              onAdd()
            }}
          />
        </SimpleGrid>
        <Group justify="center">
          <Button variant="secondary" size="sm" disabled={!complete} onClick={onAdd}>
            Add Metadata
          </Button>
        </Group>
      </Stack>
    </Stack>
  )
}
