import { Anchor, Box, Divider, Flex, Group, SimpleGrid, Stack, Text, ThemeIcon, Title } from '@mantine/core'
import { SearchCode, ShieldCheck, Sparkles } from 'lucide-react'
import List from '@/components/List'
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

// An example row in the rules list's own shape, so the admin sees what a rule
// is before creating one. Dimmed, labeled and with no action: it is not a rule.
function ExampleRule() {
  return (
    <Stack gap="xs">
      <Text size="xs" fw={600} c="dimmed" tt="uppercase">
        Example
      </Text>
      <List aria-label="Example rule">
        <Box>
          <Flex p="lg" align="center" justify="space-between" gap="md">
            <Stack gap="xs" flex={1} miw={0}>
              <Text fw={500} fz="lg" c="dimmed">
                Production writes
              </Text>
              <Text size="sm" c="dimmed">
                pg-prod · High: Hold for approval · Medium: Warn
              </Text>
            </Stack>
          </Flex>
        </Box>
      </List>
    </Stack>
  )
}

// One block, centered in the page height, so no empty band is left below it.
export default function AnalyzerEmptyState({ title, description, action }) {
  return (
    <Stack gap="xl" justify="center" mih="60vh">
      <ExampleRule />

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

      <Divider />

      <SimpleGrid cols={{ base: 1, sm: 3 }} spacing="xl">
        {VALUE_POINTS.map(({ icon: Icon, title: pointTitle, description: pointText }) => (
          <Group key={pointTitle} gap="md" align="flex-start" wrap="nowrap">
            <ThemeIcon variant="light" color="gray" size={40}>
              <Icon size={20} aria-hidden="true" />
            </ThemeIcon>
            <Stack gap={4}>
              <Text fw={600}>{pointTitle}</Text>
              <Text size="sm" c="dimmed">
                {pointText}
              </Text>
            </Stack>
          </Group>
        ))}
      </SimpleGrid>
    </Stack>
  )
}
