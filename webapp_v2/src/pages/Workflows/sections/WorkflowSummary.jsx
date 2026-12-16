import { Group, Paper, Stack, Text } from '@mantine/core'
import { Link2 } from 'lucide-react'
import Button from '@/components/Button'
import CopyButton from '@/components/CopyButton'
import { useUserStore } from '@/stores/useUserStore'
import { formatFullDate } from '@/utils/datetime'
import { showSnackbar } from '@/utils/snackbar'

function Fact({ label, value }) {
  return (
    <Stack gap={4} miw={0}>
      <Text size="xs" c="dimmed">
        {label}
      </Text>
      <Text fw={600} truncate>
        {value}
      </Text>
    </Stack>
  )
}

export default function WorkflowSummary({ correlationId, summary }) {
  const disableClipboard = useUserStore((s) => s.disableClipboard)

  const share = async () => {
    try {
      await navigator.clipboard.writeText(window.location.href)
      showSnackbar({ level: 'success', text: 'Workflow link copied.' })
    } catch {
      showSnackbar({ level: 'error', text: 'Failed to copy the link.' })
    }
  }

  return (
    <Paper withBorder p="lg">
      <Stack gap="md">
        <Group justify="space-between" wrap="wrap" gap="sm">
          <Group gap="xs" wrap="nowrap" miw={0}>
            <Text size="sm" c="dimmed">
              Correlation ID
            </Text>
            <Text size="sm" ff="monospace" truncate title={correlationId}>
              {correlationId}
            </Text>
            <CopyButton value={correlationId} label="Copy correlation ID" />
          </Group>
          {!disableClipboard && (
            <Button variant="secondary" size="sm" leftSection={<Link2 size={16} />} onClick={share}>
              Share
            </Button>
          )}
        </Group>
        <Group gap="xl" wrap="wrap">
          <Fact label="Sessions" value={String(summary.count)} />
          <Fact label="Started" value={summary.startedAt ? formatFullDate(summary.startedAt) : '—'} />
          <Fact label="Last Session at" value={summary.lastStartedAt ? formatFullDate(summary.lastStartedAt) : '—'} />
          <Fact label="Succeeded" value={String(summary.succeeded)} />
          {summary.failed > 0 && <Fact label="Errors" value={String(summary.failed)} />}
          {summary.running > 0 && <Fact label="In flight" value={String(summary.running)} />}
        </Group>
      </Stack>
    </Paper>
  )
}
