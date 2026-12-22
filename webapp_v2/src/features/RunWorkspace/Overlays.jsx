import { useState } from 'react'
import { Group, Image, Loader, Paper, Stack, Text } from '@mantine/core'
import { Info, X } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Badge from '@/components/Badge'
import Tooltip from '@/components/Tooltip'
import classes from './RunWorkspace.module.css'

const LOGO = '/images/ai-session-analyzer-logo.svg'
// The thinking card and its verdict share one width, so the card does not jump.
const CARD = { w: 523, maw: 'calc(100% - 2 * var(--mantine-spacing-sm))', shadow: 'xl' }

export function AnalyzerThinking() {
  return (
    <Paper className={classes.floatBottom} p="lgAlt" withBorder role="status" {...CARD}>
      <Group gap="sm" wrap="nowrap">
        <Image src={LOGO} alt="" w={40} h={40} />
        <Stack gap={2}>
          <Text fw={700}>AI Analyzer is thinking...</Text>
          <Text size="sm" c="dimmed">
            This may take a few moments.
          </Text>
        </Stack>
        <Loader size="sm" ml="auto" />
      </Group>
    </Paper>
  )
}

export function AnalyzerBlocked({ title, explanation }) {
  const [dismissed, setDismissed] = useState(false)
  if (dismissed) return null
  return (
    <Paper className={classes.floatBottom} p="lgAlt" withBorder role="alert" {...CARD}>
      <Group gap="sm" wrap="nowrap" align="flex-start">
        <Image src={LOGO} alt="" w={40} h={40} />
        <Stack gap="xs" flex={1}>
          <Group gap="xs" justify="space-between">
            <Text fw={700}>{title}</Text>
            <Badge variant="danger">Action Blocked</Badge>
          </Group>
          <Text size="sm">{explanation}</Text>
        </Stack>
        <Tooltip label="Dismiss">
          <ActionIcon variant="subtle" color="gray" size="sm" aria-label="Dismiss" onClick={() => setDismissed(true)}>
            <X size={16} />
          </ActionIcon>
        </Tooltip>
      </Group>
    </Paper>
  )
}

export function RequirementsCallout({ onDismiss }) {
  return (
    <Paper className={classes.floatTop} p="md" shadow="float" variant="warning" data-callout role="note" maw={280}>
      <Group gap="xs" wrap="nowrap" align="flex-start">
        <Info size={16} aria-hidden />
        <Stack gap={2} flex={1}>
          <Text size="sm" fw={700}>
            This resource role requires additional information
          </Text>
          <Text size="xs">Additional information will be requested before completing your execution.</Text>
        </Stack>
        <Tooltip label="Dismiss">
          <ActionIcon variant="subtle" color="gray" size="sm" aria-label="Dismiss" onClick={onDismiss}>
            <X size={14} />
          </ActionIcon>
        </Tooltip>
      </Group>
    </Paper>
  )
}
