import { useState } from 'react'
import { Group, Paper, Stack, Text } from '@mantine/core'
import { Info, KeyRound } from 'lucide-react'
import Button from '@/components/Button'
import Code from '@/components/Code'
import Tooltip from '@/components/Tooltip'
import workspace from '@/features/RunWorkspace/RunWorkspace.module.css'
import { messageOf } from '@/features/RunWorkspace/helpers'
import { federationService } from '@/services/federation'
import { showSnackbar } from '@/utils/snackbar'
import classes from '../Terminal.module.css'

const BLOCKED_TITLE = 'Connect your Google account to run'
const BLOCKED_TEXT =
  "This run was blocked because your Google account isn't connected to this resource. Connect it, then run again."

export function FederationCallout({ roleName, blocked }) {
  const [connecting, setConnecting] = useState(false)
  const connect = async () => {
    setConnecting(true)
    try {
      const { data } = await federationService.oauthAuthorize(roleName, window.location.href)
      if (data?.url) window.location.href = data.url
      else setConnecting(false)
    } catch (err) {
      setConnecting(false)
      showSnackbar({ level: 'error', text: 'Failed to start Google authorization', description: messageOf(err) })
    }
  }
  return (
    <Paper className={workspace.floatTop} p="md" shadow="float" variant="warning" data-callout role="note" maw={320}>
      <Group gap="xs" wrap="nowrap" align="flex-start">
        <KeyRound size={16} aria-hidden />
        <Stack gap="xs" flex={1}>
          <Text size="sm" fw={700}>
            {blocked ? BLOCKED_TITLE : 'Connect your Google account'}
          </Text>
          <Text size="xs">
            {blocked
              ? BLOCKED_TEXT
              : 'This resource runs queries as you. Connect your Google account once to authorize access, then run again.'}
          </Text>
          <Group>
            <Button variant="secondary" size="sm" loading={connecting} onClick={connect}>
              Connect Google account
            </Button>
          </Group>
        </Stack>
      </Group>
    </Paper>
  )
}

export function StdinBar({ command }) {
  const text = (command || []).join(' ')
  return (
    <Group gap="xsAlt" wrap="nowrap" p="sm" className={classes.stdin}>
      <Code>{`stdin → ${text}`}</Code>
      <Tooltip label={`Your script streams to ${text} via stdin`}>
        <Info size={16} aria-label={`Your script streams to ${text} via stdin`} />
      </Tooltip>
    </Group>
  )
}
