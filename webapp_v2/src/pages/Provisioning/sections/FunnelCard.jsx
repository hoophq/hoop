import { Group, Paper, Progress, Stack, Text } from '@mantine/core'

export default function FunnelCard({ title, text, value, total, pending }) {
  return (
    <Paper withBorder p="md">
      <Stack gap="sm">
        <Group justify="space-between">
          <Text fw={600}>{title}</Text>
          <Text size="sm" c="dimmed">
            {text}
          </Text>
        </Group>
        <Progress value={(value / total) * 100} color={pending ? 'amber' : 'gray'} aria-label={`${title}: ${text}`} />
      </Stack>
    </Paper>
  )
}
