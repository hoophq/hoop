import { Group, Paper, Stack, Text, Title } from '@mantine/core'
import Badge from '@/components/Badge'
import { maskPreview } from '@/pages/sidecarRuleVocabulary'
import { regionLabel, strategyLabel, templateProtocols } from './catalog'
import { MaskingTemplateBadges } from './MaskingGallery'

// The example names the template's own first type: a credit card under the
// Brazil template reads as a mistake.
function strategyExample(rule) {
  const entity = rule.entities?.[0]
  if (rule.strategy === 'redact' && entity) return `Each match becomes [REDACTED:${entity}].`
  if (rule.strategy === 'mask') return 'Each match becomes asterisks of the same length.'
  return maskPreview(rule.strategy, { keepLast: rule.keep_last })
}

// What a template masks and why, in words. The actions that apply it are the
// caller's.
export default function MaskingTemplateDetail({ template, added }) {
  const rule = template.sidecar.rules[0]
  return (
    <Stack gap="lg">
      <MaskingTemplateBadges template={template} added={added} />
      <Text size="sm">{template.why}</Text>
      {template.notice && (
        <Paper variant="warning" p="md" data-callout>
          <Text size="sm">{template.notice}</Text>
        </Paper>
      )}
      <Stack gap="xs">
        <Title order={3}>What it masks</Title>
        <Group gap="xs">
          {(rule.entities ?? []).map((e) => (
            <Badge key={e} color="gray" variant="light" size="sm">
              {e}
            </Badge>
          ))}
        </Group>
      </Stack>
      <Stack gap="xs">
        <Title order={3}>How</Title>
        <Text size="sm">{strategyLabel(rule.strategy)}</Text>
        <Text size="sm" c="dimmed">
          {strategyExample(rule)}
        </Text>
      </Stack>
      <Stack gap="xs">
        <Title order={3}>Runs on</Title>
        <Text size="sm">{templateProtocols(template)}</Text>
        <Text size="sm" c="dimmed">
          {regionLabel(template.region)}
        </Text>
        {template.default && (
          <Text size="sm" c="dimmed">
            A new listener of this protocol gets it, unless the listener already masks data or the plan's rule limit is reached. Remove it from the listener to turn it off.
          </Text>
        )}
      </Stack>
    </Stack>
  )
}
