import { Group, Loader, Stack, Text, ThemeIcon } from '@mantine/core'
import { Check, X } from 'lucide-react'
import Button from '@/components/Button'
import SectionRow from '@/components/SectionRow'

function TaskRow({ task, onRetry }) {
  const icon = {
    done: (
      <ThemeIcon size={20} variant="light" color="green" aria-label="Added">
        <Check size={12} />
      </ThemeIcon>
    ),
    failed: (
      <ThemeIcon size={20} variant="light" color="red" aria-label="Failed">
        <X size={12} />
      </ThemeIcon>
    ),
    running: <Loader size={16} aria-label="Adding" />,
  }[task.status]
  return (
    <Stack gap={2}>
      <Group justify="space-between" wrap="nowrap" gap="sm">
        <Group gap="sm" wrap="nowrap" miw={0}>
          {icon}
          <Text size="sm">{task.label}</Text>
        </Group>
        {task.status === 'failed' && (
          <Button variant="secondary" size="sm" onClick={() => onRetry(task.key)}>
            Retry
          </Button>
        )}
      </Group>
      {task.error && (
        <Text size="xs" c="red" pl={28}>
          {task.error}
        </Text>
      )}
    </Stack>
  )
}

/**
 * The overview of the Create flow: each change the Policies step made, with
 * a retry for one that failed. The sidecar stands either way.
 */
export default function StoredInHoop({ tasks, onRetry }) {
  const restart = tasks.some((t) => t.kind === 'analyzer') ? ' The AI Analyzer starts at the next restart.' : ''
  return (
    <SectionRow
      title="Stored in Hoop"
      description={`The sidecar loads these from Hoop. Change them below or on the sidecar page.${restart}`}
    >
      <Stack gap="sm">
        {tasks.map((t) => (
          <TaskRow key={t.key} task={t} onRetry={onRetry} />
        ))}
      </Stack>
    </SectionRow>
  )
}
