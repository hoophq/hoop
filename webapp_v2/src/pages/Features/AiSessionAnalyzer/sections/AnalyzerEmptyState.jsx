import { Anchor, Divider, Group, Paper, SimpleGrid, Stack, Text, Title } from '@mantine/core'
import { SearchCode, ShieldCheck, Sparkles } from 'lucide-react'
import Badge from '@/components/Badge'
import { docsUrl } from '@/utils/docsUrl'

// DES-259: the first-visit banner is gone. Its three points live under the
// empty state, as a row with no card, so none of them reads as a control.
const VALUE_POINTS = [
  {
    icon: SearchCode,
    title: 'Real-time risk analysis',
    description: 'Analyze commands before execution to prevent security and reliability risks.',
  },
  {
    icon: ShieldCheck,
    title: 'Configurable rules',
    description: 'Set the action for each risk level: allow, warn, hold for approval or block.',
  },
  {
    icon: Sparkles,
    title: 'Context-aware AI decisions',
    description: 'Use schema, indexes and resource context to deliver accurate risk assessments.',
  },
]

// One example row, so the admin sees what a rule is before creating one. It
// has no action: it is not a rule.
function ExampleRule() {
  return (
    <Paper withBorder p="xl" aria-label="Example rule">
      <Stack gap="sm">
        <Group gap="sm">
          <Text fw={500} fz="lg" c="dimmed">
            Production writes
          </Text>
          <Badge tag chip variant="light" color="gray">
            Example
          </Badge>
        </Group>
        <Text size="sm" c="dimmed">
          pg-prod listener · High: Hold for approval · Medium: Warn · Low: Allow
        </Text>
      </Stack>
    </Paper>
  )
}

export default function AnalyzerEmptyState({ title, description, action }) {
  return (
    <Stack gap="xl">
      <Group justify="space-between" align="center" gap="lg">
        <Stack gap={4}>
          <Title order={2} size="h3">
            {title}
          </Title>
          {description && <Text c="dimmed">{description}</Text>}
        </Stack>
        <Group gap="lg">
          <Anchor href={docsUrl.features.aiSessionAnalyzer} target="_blank" size="sm">
            Read the AI Analyzer documentation
          </Anchor>
          {action}
        </Group>
      </Group>

      <ExampleRule />

      <Divider />

      <SimpleGrid cols={{ base: 1, sm: 3 }} spacing="xl">
        {VALUE_POINTS.map(({ icon: Icon, title: pointTitle, description: pointText }) => (
          <Group key={pointTitle} gap="md" align="flex-start" wrap="nowrap">
            <Text c="indigo" lh={0} pt={2}>
              <Icon size={24} aria-hidden="true" />
            </Text>
            <Stack gap={4}>
              <Text fw={600} size="lg">
                {pointTitle}
              </Text>
              <Text size="md" c="dimmed">
                {pointText}
              </Text>
            </Stack>
          </Group>
        ))}
      </SimpleGrid>
    </Stack>
  )
}
