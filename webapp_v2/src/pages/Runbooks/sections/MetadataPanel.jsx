import { Group, SimpleGrid, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import Switch from '@/components/Switch'
import TextInput from '@/components/TextInput'
import { useRunbooksRunnerStore } from '../store'
import classes from '../Runbooks.module.css'

export default function MetadataPanel() {
  const rows = useRunbooksRunnerStore((s) => s.metadataRows)
  const draft = useRunbooksRunnerStore((s) => s.metadataDraft)
  const keep = useRunbooksRunnerStore((s) => s.keepMetadata)
  const setRow = useRunbooksRunnerStore((s) => s.setMetadataRow)
  const setDraft = useRunbooksRunnerStore((s) => s.setMetadataDraft)
  const add = useRunbooksRunnerStore((s) => s.addMetadata)
  const toggleKeep = useRunbooksRunnerStore((s) => s.toggleKeepMetadata)

  return (
    <Stack gap={0} h="100%" className={classes.metadata} component="aside" aria-label="Metadata">
      <Group className={classes.bar} px="md">
        <Text fw={700}>Metadata</Text>
      </Group>
      <Stack gap="md" p="md">
        <Switch label="Keep Metadata after running" checked={keep} onChange={toggleKeep} />
        <SimpleGrid cols={2} spacing="xs" verticalSpacing="xs">
          {rows.map((row, index) => [
            <TextInput
              key={`k${index}`}
              aria-label={`Metadata name ${index + 1}`}
              placeholder="Name"
              value={row.key}
              onChange={(e) => setRow(index, 'key', e.currentTarget.value)}
            />,
            <TextInput
              key={`v${index}`}
              aria-label={`Metadata value ${index + 1}`}
              placeholder="Value"
              value={row.value}
              onChange={(e) => setRow(index, 'value', e.currentTarget.value)}
            />,
          ])}
          <TextInput
            aria-label="New metadata name"
            placeholder="Name"
            value={draft.key}
            onChange={(e) => setDraft('key', e.currentTarget.value)}
          />
          <TextInput
            aria-label="New metadata value"
            placeholder="Value"
            value={draft.value}
            onChange={(e) => setDraft('value', e.currentTarget.value)}
          />
        </SimpleGrid>
        <Group justify="center">
          <Button variant="secondary" size="sm" onClick={add}>
            Add Metadata
          </Button>
        </Group>
      </Stack>
    </Stack>
  )
}
