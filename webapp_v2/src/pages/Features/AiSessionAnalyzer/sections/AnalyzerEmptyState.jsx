import { Anchor, Image, Paper, SimpleGrid, Stack, Text, ThemeIcon, Title } from '@mantine/core'
import { SearchCode, ShieldCheck, Sparkles } from 'lucide-react'
import { docsUrl } from '@/utils/docsUrl'

// DES-259: the first-visit banner is gone. Its three points live here.
const VALUE_POINTS = [
  {
    icon: SearchCode,
    title: 'Real-time risk analysis',
    description: 'Analyze commands before execution to prevent security and reliability risks.',
  },
  {
    icon: ShieldCheck,
    title: 'Configurable rules',
    description: 'Admins define alert or block rules per resource.',
  },
  {
    icon: Sparkles,
    title: 'Context-aware AI decisions',
    description: 'Use schema, indexes and resource context to deliver accurate risk assessments.',
  },
]

export default function AnalyzerEmptyState({ title, description, action }) {
  return (
    <Stack align="center" gap="xlAlt" py="xlAlt">
      <Image src="/images/illustrations/empty-state.png" alt="" w={260} fit="contain" />

      <Stack align="center" gap="xs" maw={520}>
        <Title order={2} ta="center" textWrap="balance">
          {title}
        </Title>
        {description && (
          <Text size="md" c="dimmed" ta="center">
            {description}
          </Text>
        )}
      </Stack>

      <SimpleGrid cols={{ base: 1, sm: 3 }} spacing="md" maw={880} w="100%">
        {VALUE_POINTS.map(({ icon: Icon, title: pointTitle, description: pointText }) => (
          <Paper key={pointTitle} withBorder p="lg">
            <Stack gap="md">
              <ThemeIcon size={40} variant="light" color="indigo">
                <Icon size={20} aria-hidden="true" />
              </ThemeIcon>
              <Stack gap={4}>
                <Text fw={600}>{pointTitle}</Text>
                <Text size="sm" c="dimmed">{pointText}</Text>
              </Stack>
            </Stack>
          </Paper>
        ))}
      </SimpleGrid>

      <Stack align="center" gap="sm">
        {action}
        <Anchor href={docsUrl.features.aiSessionAnalyzer} target="_blank" size="sm">
          Read the AI Analyzer documentation
        </Anchor>
      </Stack>
    </Stack>
  )
}
