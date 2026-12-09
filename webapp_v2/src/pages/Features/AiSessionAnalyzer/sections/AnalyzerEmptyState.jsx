import { Group, Stack, Text, Title } from '@mantine/core'
import { SearchCode, ShieldCheck, Sparkles } from 'lucide-react'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'
import { docsUrl } from '@/utils/docsUrl'
import { TRAFFIC_AGENT, TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'

// DES-259: the first-visit banner is gone. Its three points are a plain list
// under the title, with no card, so none of them reads as a control.
const ACTIONS = {
  [TRAFFIC_SIDECAR]: 'allow, warn, hold for approval or block',
  [TRAFFIC_AGENT]: 'allow, block or require an access request',
}

function valuePoints(traffics) {
  const only = traffics.length === 1 ? ACTIONS[traffics[0]] : null
  return [
    {
      icon: SearchCode,
      title: 'Real-time risk analysis',
      description: 'Analyze commands before execution to prevent security and reliability risks.',
    },
    {
      icon: ShieldCheck,
      title: 'Configurable rules',
      description: only
        ? `Set the action for each risk level: ${only}.`
        : 'Set the action for each risk level, from allowing a command to blocking it.',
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
    // Spacing follows the design ref (DES-259, option B): 16 between blocks,
    // 20 between points, 24 between the buttons.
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
