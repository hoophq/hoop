import { Group, Stack, Text, Title } from '@mantine/core'
import { SearchCode, ShieldCheck, Sparkles } from 'lucide-react'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'
import { docsUrl } from '@/utils/docsUrl'
import { TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'
import { levelActionsHint } from '../helpers'

// DES-259: the banner's three points, as a plain list with no card.
function valuePoints(traffics) {
  return [
    {
      icon: SearchCode,
      title: 'Real-time risk analysis',
      description: 'Analyze commands before execution to prevent security and reliability risks.',
    },
    {
      icon: ShieldCheck,
      title: 'Configurable rules',
      description: levelActionsHint(traffics),
    },
    {
      icon: Sparkles,
      title: 'Context-aware AI decisions',
      description: 'Use schema, indexes and resource context to deliver accurate risk assessments.',
    },
  ]
}

// The docs follow the rule the admin can create.
const docsFor = (traffics) =>
  traffics.includes(TRAFFIC_SIDECAR) ? docsUrl.sidecar.aiAnalyzer : docsUrl.features.aiSessionAnalyzer

export default function AnalyzerEmptyState({ title, description, action, traffics = [] }) {
  return (
    // Spacing of design ref B (DES-259): 16 between blocks, 20 between points.
    <Stack gap="mdAlt" pt="lgAlt">
      <Title order={2}>{title}</Title>
      {description && <Text c="dimmed">{description}</Text>}

      {/* Indigo icons, as in the design ref: a design call that breaks the
          hoop-ui "indigo is the action" rule (DES-259). */}
      <Stack gap="lg" py="smAlt">
        {valuePoints(traffics).map(({ icon: Icon, title: pointTitle, description: pointText }) => (
          <Group key={pointTitle} gap="mdAlt" align="flex-start" wrap="nowrap">
            <Text c="indigo" lh={0} pt={2}>
              <Icon size={20} aria-hidden="true" />
            </Text>
            <Stack gap={2}>
              <Title order={3} size="h5" fw={600}>
                {pointTitle}
              </Title>
              <Text size="sm" c="dimmed">
                {pointText}
              </Text>
            </Stack>
          </Group>
        ))}
      </Stack>

      <Group gap="lgAlt" pt="smAlt">
        {action}
        <DocsBtnCallOut href={docsFor(traffics)} text="AI Analyzer documentation" />
      </Group>
    </Stack>
  )
}
