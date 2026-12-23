import { useEffect, useState } from 'react'
import { Group, SimpleGrid, Stack, Text, VisuallyHidden } from '@mantine/core'
import Button from '@/components/Button'
import Switch from '@/components/Switch'
import TextInput from '@/components/TextInput'
import classes from './RunWorkspace.module.css'

const HINT_ID = 'metadata-hint'
const FEEDBACK_MS = 3000

export default function MetadataPanel({
  rows,
  draft,
  keep,
  onRowChange,
  onDraftChange,
  onAdd,
  onToggleKeep,
  addOnEnter = false,
}) {
  const [feedback, setFeedback] = useState('')
  const complete = Boolean(draft.key && draft.value)
  const hint = addOnEnter ? HINT_ID : undefined

  useEffect(() => {
    if (!feedback) return
    const timer = setTimeout(() => setFeedback(''), FEEDBACK_MS)
    return () => clearTimeout(timer)
  }, [feedback])

  const add = () => {
    if (addOnEnter) {
      if (!complete) return
      setFeedback(`Metadata added: ${draft.key} = ${draft.value}`)
    }
    onAdd()
  }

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
              aria-describedby={hint}
              placeholder="Name"
              value={row.key}
              onChange={(e) => onRowChange(index, 'key', e.currentTarget.value)}
            />,
            <TextInput
              key={`v${index}`}
              aria-label={`Metadata value ${index + 1}`}
              aria-describedby={hint}
              placeholder="Value"
              value={row.value}
              onChange={(e) => onRowChange(index, 'value', e.currentTarget.value)}
            />,
          ])}
          <TextInput
            aria-label="New metadata name"
            aria-describedby={hint}
            placeholder="Name"
            value={draft.key}
            onChange={(e) => onDraftChange('key', e.currentTarget.value)}
          />
          <TextInput
            aria-label="New metadata value"
            aria-describedby={hint}
            placeholder="Value"
            value={draft.value}
            onChange={(e) => onDraftChange('value', e.currentTarget.value)}
            onKeyDown={
              addOnEnter
                ? (e) => {
                    if (e.key !== 'Enter' || !complete) return
                    e.preventDefault()
                    add()
                  }
                : undefined
            }
          />
        </SimpleGrid>
        {addOnEnter && (
          <>
            <VisuallyHidden id={HINT_ID}>Press Enter to add metadata entry. Fill both name and value fields.</VisuallyHidden>
            <VisuallyHidden role="status" aria-live="polite">
              {feedback}
            </VisuallyHidden>
          </>
        )}
        <Group justify="center">
          <Button
            variant="secondary"
            size="sm"
            disabled={addOnEnter && !complete}
            title={addOnEnter && !complete ? 'Fill both name and value fields to add metadata' : undefined}
            onClick={add}
          >
            Add Metadata
          </Button>
        </Group>
      </Stack>
    </Stack>
  )
}
