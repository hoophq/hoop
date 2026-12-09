import { Divider, Group, Paper, SimpleGrid, Stack, Text, Title } from '@mantine/core'
import { SearchCode, ShieldCheck, Sparkles } from 'lucide-react'
import Badge from '@/components/Badge'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'
import { docsUrl } from '@/utils/docsUrl'
import { TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'

// DES-259: the first-visit banner is gone. Its three points live under the
// empty state, as a row with no card, so none of them reads as a control.
// "Configurable rules" names no action: Warn exists on sidecar rules only.
const VALUE_POINTS = [
  {
    icon: SearchCode,
    title: 'Real-time risk analysis',
    description: 'Analyze commands before execution to prevent security and reliability risks.',
  },
  {
    icon: ShieldCheck,
    title: 'Configurable rules',
    description: 'Set the action for each risk level, from allowing a command to blocking it.',
  },
  {
    icon: Sparkles,
    title: 'Context-aware AI decisions',
    description: 'Use schema, indexes and resource context to deliver accurate risk assessments.',
  },
]

// The example and the docs follow the rule the admin can create: a sidecar
// rule targets a listener, an agent rule a Resource Role with its own actions.
const BY_TRAFFIC = {
  sidecar: {
    summary: 'pg-prod listener · High: Hold for approval · Medium: Warn · Low: Allow',
    docs: docsUrl.sidecar.aiAnalyzer,
  },
  agent: {
    summary:
      'pg-prod Resource Role · High: Block execution · Medium: Require access request · Low: Allow execution',
    docs: docsUrl.features.aiSessionAnalyzer,
  },
}

// One example row, so the admin sees what a rule is before creating one. It
// has no action: it is not a rule.
function ExampleRule({ summary }) {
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
          {summary}
        </Text>
      </Stack>
    </Paper>
  )
}

export default function AnalyzerEmptyState({ title, description, action, traffics = [] }) {
  const example = traffics.includes(TRAFFIC_SIDECAR) ? BY_TRAFFIC.sidecar : BY_TRAFFIC.agent

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="center" gap="lg">
        <Stack gap={4}>
          <Title order={2} size="h3">
            {title}
          </Title>
          {description && <Text c="dimmed">{description}</Text>}
        </Stack>
        <Group gap="sm">
          <DocsBtnCallOut href={example.docs} text="AI Analyzer documentation" />
          {action}
        </Group>
      </Group>

      <ExampleRule summary={example.summary} />

      <Divider />

      {/* Three columns only from lg: at md the sidebar leaves each column too
          narrow for its heading beside the icon. */}
      <SimpleGrid cols={{ base: 1, lg: 3 }} spacing="xl">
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
