import { useEffect, useState } from 'react'
import { Anchor, Group, Stack, Text, Title } from '@mantine/core'
import Button from '@/components/Button'
import ConfirmDialog from '@/components/ConfirmDialog'
import PageLoader from '@/components/PageLoader'
import Tabs from '@/components/Tabs'
import { docsUrl } from '@/utils/docsUrl'
import { useAuthConfigStore } from './store'
import GeneralTab from './GeneralTab'
import AdvancedTab from './AdvancedTab'

const TROUBLESHOOTING_URL = `${docsUrl.setup.configuration.identityProviders}#troubleshooting`

export default function IntegrationsAuthentication() {
  const status = useAuthConfigStore((s) => s.status)
  const error = useAuthConfigStore((s) => s.error)
  const saving = useAuthConfigStore((s) => s.saving)
  const generating = useAuthConfigStore((s) => s.generating)
  const load = useAuthConfigStore((s) => s.load)
  const save = useAuthConfigStore((s) => s.save)
  const [tab, setTab] = useState('general')
  const [confirming, setConfirming] = useState(false)

  useEffect(() => {
    load()
  }, [load])

  const handleConfirm = async () => {
    await save()
    setConfirming(false)
  }

  if (status === 'idle' || status === 'loading') return <PageLoader h={400} />

  if (status === 'error') {
    return (
      <Stack align="center" gap="md">
        <PageLoader error h={300} message="Failed to load the authentication configuration." description={error} />
        <Button variant="secondary" onClick={() => load()}>
          Try again
        </Button>
      </Stack>
    )
  }

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Authentication</Title>
          <Text size="md" c="dimmed">
            Choose how people sign in to Hoop and how their accounts are managed.
          </Text>
        </Stack>
        <Button loading={saving} disabled={generating} onClick={() => setConfirming(true)}>
          Save
        </Button>
      </Group>

      <Tabs value={tab} onChange={setTab}>
        <Tabs.List aria-label="Authentication tabs">
          <Tabs.Tab value="general">General</Tabs.Tab>
          <Tabs.Tab value="advanced">Advanced configuration</Tabs.Tab>
        </Tabs.List>
        <Tabs.Panel value="general" pt="xl">
          <GeneralTab />
        </Tabs.Panel>
        <Tabs.Panel value="advanced" pt="xl">
          <AdvancedTab />
        </Tabs.Panel>
      </Tabs>

      <ConfirmDialog
        opened={confirming}
        title="Save authentication configuration?"
        confirmLabel="Save configuration"
        danger
        loading={saving}
        onConfirm={handleConfirm}
        onClose={() => setConfirming(false)}
      >
        <Text size="sm">
          Changing authentication settings may prevent access to your organization if misconfigured.
        </Text>
        <Text size="sm">
          If you lose access, refer to the{' '}
          <Anchor href={TROUBLESHOOTING_URL} target="_blank" rel="noopener noreferrer" size="sm">
            troubleshooting documentation
          </Anchor>{' '}
          for recovery procedures.
        </Text>
        <Text size="sm" fw={600}>
          Are you sure you want to save these changes?
        </Text>
      </ConfirmDialog>
    </Stack>
  )
}
