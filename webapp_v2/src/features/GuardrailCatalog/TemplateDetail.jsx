import { List, Stack, Text, Title } from '@mantine/core'
import { catalogProtocolLabel, describeTemplate } from './catalog'
import { useAgentsEnabled } from '@/modes/agents'
import { TemplateBadges } from './GuardrailGallery'

// What a template does and why, in words. The actions that apply it are the
// caller's: the Guardrails page and the sidecar dialog add it differently.
export default function TemplateDetail({ template, added }) {
  const agents = useAgentsEnabled()
  const rules = describeTemplate(template)
  return (
    <Stack gap="lg">
      <TemplateBadges template={template} added={added} />
      <Text size="sm">{template.why ?? template.summary}</Text>
      <Stack gap="xs">
        <Title order={3}>What it does</Title>
        <List size="sm" spacing={4}>
          {rules.map((sentence) => (
            <List.Item key={sentence}>{sentence}</List.Item>
          ))}
        </List>
      </Stack>
      <Stack gap="xs">
        <Title order={3}>Runs on</Title>
        <Text size="sm">{template.protocols.map(catalogProtocolLabel).join(', ')}</Text>
        {!template.sidecar && (
          <Text size="sm" c="dimmed">
            Agents only: a sidecar cannot run this template.
          </Text>
        )}
        {agents && !template.agent && (
          <Text size="sm" c="dimmed">
            Sidecars only: an agent cannot run this template.
          </Text>
        )}
        {template.default && (
          <Text size="sm" c="dimmed">
            A new listener of this protocol gets it, unless the listener already has Guardrails or the plan's rule limit is reached. Remove it from the listener to turn it off.
          </Text>
        )}
      </Stack>
    </Stack>
  )
}
