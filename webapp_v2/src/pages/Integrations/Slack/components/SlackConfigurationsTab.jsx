import { useState } from 'react'
import { Anchor, Grid, Group, Stack, Text, Title } from '@mantine/core'
import { showSnackbar } from '@/utils/snackbar'
import PasswordInput from '@/components/PasswordInput'
import TextInput from '@/components/TextInput'
import Button from '@/components/Button'
import Switch from '@/components/Switch'

const SLACK_DOCS_URL = 'https://hoop.dev/docs/integrations/slack'

// GET /plugins/slack returns envvars base64-encoded; on decode failure the
// raw value is shown (mirrors the legacy base64-decode-safe behavior).
function decodeBase64Safe(value) {
  if (!value) return ''
  try {
    return atob(value)
  } catch {
    return value
  }
}

/**
 * Slack App token configuration: pre-fills the decoded tokens and saves
 * them base64-encoded via PUT /plugins/slack/config. The control plane names
 * the channel a fallback and links its own docs.
 */
function SlackConfigurationsTab({
  plugin,
  saving,
  onSave,
  channelLabel = 'Slack channel',
  channelDescription,
  docsHref = SLACK_DOCS_URL,
}) {
  const savedBotToken = plugin?.config?.envvars?.SLACK_BOT_TOKEN
  const savedAppToken = plugin?.config?.envvars?.SLACK_APP_TOKEN
  const savedSlackChannel = plugin?.config?.envvars?.SLACK_CHANNEL
  const savedLookupByEmail = plugin?.config?.envvars?.SLACK_LOOKUP_BY_EMAIL
  const savedLookupEnabled = ['true', '1'].includes(decodeBase64Safe(savedLookupByEmail).trim().toLowerCase())

  const [botToken, setBotToken] = useState(() => decodeBase64Safe(savedBotToken))
  const [appToken, setAppToken] = useState(() => decodeBase64Safe(savedAppToken))
  const [slackChannel, setSlackChannel] = useState(() => decodeBase64Safe(savedSlackChannel))
  const [lookupByEmail, setLookupByEmail] = useState(() => savedLookupEnabled)

  // Re-sync the inputs when the saved values change (e.g. after a refetch
  // following save) — state-during-render pattern, keyed by the raw values.
  const [prevSaved, setPrevSaved] = useState({
    bot: savedBotToken,
    app: savedAppToken,
    channel: savedSlackChannel,
    lookup: savedLookupByEmail,
  })
  if (
    prevSaved.bot !== savedBotToken ||
    prevSaved.app !== savedAppToken ||
    prevSaved.channel !== savedSlackChannel ||
    prevSaved.lookup !== savedLookupByEmail
  ) {
    setPrevSaved({ bot: savedBotToken, app: savedAppToken, channel: savedSlackChannel, lookup: savedLookupByEmail })
    setBotToken(decodeBase64Safe(savedBotToken))
    setAppToken(decodeBase64Safe(savedAppToken))
    setSlackChannel(decodeBase64Safe(savedSlackChannel))
    setLookupByEmail(savedLookupEnabled)
  }

  function handleSave() {
    if (!botToken.trim() || !appToken.trim()) {
      showSnackbar({ level: 'error', text: 'Both tokens are required.' })
      return
    }
    let payload
    try {
      payload = {
        SLACK_BOT_TOKEN: btoa(botToken.trim()),
        SLACK_APP_TOKEN: btoa(appToken.trim()),
      }
      if (slackChannel.trim()) {
        payload.SLACK_CHANNEL = btoa(slackChannel.trim())
      }
      if (lookupByEmail) {
        payload.SLACK_LOOKUP_BY_EMAIL = btoa('true')
      }
    } catch {
      showSnackbar({ level: 'error', text: 'Tokens must contain only ASCII characters.' })
      return
    }
    onSave(payload, 'Slack app configured.')
  }

  return (
    <Grid columns={3} gutter="xl">
      <Grid.Col span={1}>
        <Stack gap="xs">
          <Title order={4}>Slack App Configurations</Title>
          <Text size="sm" c="dimmed">
            {'Here you will integrate with your Slack App. Please visit our doc to '}
            <Anchor href={docsHref} target="_blank" size="sm" fw={600} underline="always">
              learn how to create a Slack App.
            </Anchor>
          </Text>
        </Stack>
      </Grid.Col>
      <Grid.Col span={2}>
        <Stack gap="md">
          <PasswordInput
            label="Slack bot token"
            value={botToken}
            onChange={(e) => setBotToken(e.currentTarget.value)}
          />
          <PasswordInput
            label="Slack app token"
            value={appToken}
            onChange={(e) => setAppToken(e.currentTarget.value)}
          />
          <TextInput
            label={channelLabel}
            description={channelDescription}
            value={slackChannel}
            onChange={(e) => setSlackChannel(e.currentTarget.value)}
          />
          <Switch
            label="Automatically link Slack users by email"
            description="Look up and link matching Slack members by email on OIDC/SAML login and for sidecar owner DMs. Requires users:read and users:read.email on your Slack app."
            checked={lookupByEmail}
            onChange={(e) => setLookupByEmail(e.currentTarget.checked)}
          />
          <Group justify="flex-end">
            <Button onClick={handleSave} loading={saving}>
              Save
            </Button>
          </Group>
        </Stack>
      </Grid.Col>
    </Grid>
  )
}

export default SlackConfigurationsTab
