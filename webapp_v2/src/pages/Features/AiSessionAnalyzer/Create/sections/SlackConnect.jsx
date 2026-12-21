import { useState } from 'react'
import { Stack, Text } from '@mantine/core'
import { ExternalLink } from 'lucide-react'
import Button from '@/components/Button'
import PasswordInput from '@/components/PasswordInput'
import TextInput from '@/components/TextInput'
import { pluginsService } from '@/services/plugins'
import { showSnackbar } from '@/utils/snackbar'
import OptionalLabel from '../../components/OptionalLabel'

// The manifest of https://hoop.dev/docs/integrations/slack. Slack fills a new
// app from `manifest_json` (docs.slack.dev, "Sharing manifests").
const SLACK_MANIFEST = {
  display_information: {
    name: 'hoop',
    description: 'An app to interact with a hoop gateway instance',
    // theme-exception: the Slack app's icon color, from the documented manifest.
    background_color: '#7a7879',
  },
  features: {
    bot_user: { display_name: 'Hoop Bot', always_online: true },
    slash_commands: [
      {
        command: '/hoop',
        description: 'Subscribe to notifications sent by Hoop',
        usage_hint: 'subscribe',
        should_escape: false,
      },
    ],
  },
  oauth_config: {
    scopes: {
      bot: [
        'app_mentions:read',
        'channels:read',
        'chat:write',
        'commands',
        'im:write',
        'channels:manage',
        'groups:write',
        'mpim:write',
        'chat:write.public',
        // The gateway reads approvers' Slack accounts and emails (users.info,
        // users.lookupByEmail) to verify who acts on a review.
        'users:read',
        'users:read.email',
      ],
    },
  },
  settings: {
    event_subscriptions: { bot_events: ['app_mention'] },
    interactivity: { is_enabled: true },
    org_deploy_enabled: false,
    socket_mode_enabled: true,
    token_rotation_enabled: false,
  },
}
const CREATE_APP_URL = `https://api.slack.com/apps?new_app=1&manifest_json=${encodeURIComponent(
  JSON.stringify(SLACK_MANIFEST),
)}`

const errorText = (error) => error?.response?.data?.message || error?.message

// Saves the tokens on the slack plugin, as the Slack page does. PUT config
// replaces every envvar, so the stored ones are kept, except the channel: an
// empty channel field removes a stored one. The gateway starts the Slack app
// on save and refuses tokens it cannot start with.
async function saveTokens(envvars) {
  let stored = {}
  try {
    const { data } = await pluginsService.get('slack')
    stored = data?.config?.envvars ?? {}
  } catch (error) {
    if (error?.response?.status !== 404) throw error
    await pluginsService.create({ name: 'slack', connections: [] })
  }
  const { SLACK_CHANNEL: _channel, ...kept } = stored
  await pluginsService.updateConfig('slack', { ...kept, ...envvars })
}

// Sets up the Slack app from the approver card, without leaving the form:
// create the app from Hoop's manifest, then paste its two tokens.
export default function SlackConnect({ onConnected }) {
  const [botToken, setBotToken] = useState('')
  const [appToken, setAppToken] = useState('')
  const [channel, setChannel] = useState('')
  const [errors, setErrors] = useState({})
  const [saving, setSaving] = useState(false)

  const connect = async () => {
    const next = {}
    if (!botToken.trim().startsWith('xoxb-')) next.bot = 'Enter the bot token. It starts with xoxb-.'
    if (!appToken.trim().startsWith('xapp-')) next.app = 'Enter the app token. It starts with xapp-.'
    setErrors(next)
    if (Object.keys(next).length > 0) return
    const envvars = { SLACK_BOT_TOKEN: btoa(botToken.trim()), SLACK_APP_TOKEN: btoa(appToken.trim()) }
    if (channel.trim()) envvars.SLACK_CHANNEL = btoa(channel.trim())
    setSaving(true)
    try {
      await saveTokens(envvars)
      showSnackbar({ level: 'success', text: 'Slack connected.' })
      onConnected?.()
    } catch (error) {
      showSnackbar({ level: 'error', text: 'Failed to connect Slack.', description: errorText(error) })
    } finally {
      setSaving(false)
    }
  }

  return (
    <Stack gap="md">
      <Stack gap="xs" align="flex-start">
        <Text size="sm">1. Create the Hoop app in Slack. Its settings are filled in.</Text>
        <Button
          variant="secondary"
          size="sm"
          component="a"
          href={CREATE_APP_URL}
          target="_blank"
          rel="noreferrer"
          rightSection={<ExternalLink size={14} />}
        >
          Create Slack app
        </Button>
        <Text size="sm">2. Select Install to Workspace.</Text>
        <Text size="sm">3. In Basic Information, generate an app-level token with the connections:write scope.</Text>
        <Text size="sm">4. Paste the app token, and the bot token from OAuth & Permissions.</Text>
      </Stack>
      <PasswordInput
        label="App token"
        placeholder="xapp-..."
        value={appToken}
        error={errors.app}
        onChange={(e) => setAppToken(e.currentTarget.value)}
      />
      <PasswordInput
        label="Bot token"
        placeholder="xoxb-..."
        value={botToken}
        error={errors.bot}
        onChange={(e) => setBotToken(e.currentTarget.value)}
      />
      <TextInput
        label={<OptionalLabel>Approvals channel</OptionalLabel>}
        description="A public channel that gets every request, also when no approver linked Slack yet."
        placeholder="C0123456789"
        value={channel}
        onChange={(e) => setChannel(e.currentTarget.value)}
      />
      <Button variant="secondary" w="fit-content" onClick={connect} loading={saving}>
        Connect Slack
      </Button>
    </Stack>
  )
}
