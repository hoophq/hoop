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
            <Badge variant="light" color="red" tag>
              Action Blocked
            </Badge>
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

// The notes that float over the editor, top right, one under the other.
export function CalloutStack({ children }) {
  return (
    <Stack
      className={`${classes.floatTop} ${classes.calloutStack}`}
      gap="sm"
      w={340}
      maw="calc(100% - 2 * var(--mantine-spacing-sm))"
      mah="calc(100% - 2 * var(--mantine-spacing-sm))"
    >
      {children}
    </Stack>
  )
}

// The raised surface, not the card fill: it turns dark in a dark scope.
export function FloatingCallout({ icon: Icon, title, text, action, children }) {
  return (
    <Paper p="md" shadow="sm" withBorder bg="var(--hoop-surface-raised)" data-callout role="note">
      <Group gap="sm" wrap="nowrap" align="flex-start">
        <Icon size={16} color="var(--mantine-color-amber-light-color)" aria-hidden className={classes.calloutIcon} />
        <Stack gap={4} flex={1}>
          <Text size="sm" fw={600}>
            {title}
          </Text>
          <Text size="xs" c="dimmed">
            {text}
          </Text>
          {children}
        </Stack>
        {action}
      </Group>
    </Paper>
  )
}

export function RequirementsCallout({ onDismiss }) {
  return (
    <FloatingCallout
      icon={Info}
      title="More information required"
      text="This resource role asks for details before it runs your script. A form opens when you click Run."
      action={
        <Tooltip label="Dismiss">
          <ActionIcon variant="subtle" color="gray" size="sm" aria-label="Dismiss" onClick={onDismiss}>
            <X size={14} />
          </ActionIcon>
        </Tooltip>
      }
    />
  )
}
