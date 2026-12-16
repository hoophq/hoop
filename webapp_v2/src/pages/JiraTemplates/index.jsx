import { useEffect, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import Button from '@/components/Button'
import Tabs from '@/components/Tabs'
import PageLoader from '@/components/PageLoader'
import FullBleed from '@/layout/FullBleed'
import { useUserStore } from '@/stores/useUserStore'
import { useJiraTemplatesStore } from './store'
import TemplatesTab from './TemplatesTab'
import ConfigurationTab from './ConfigurationTab'
import JiraPromotion from './sections/JiraPromotion'

// Same persistence semantics as the legacy Runbooks Setup gate
// ("runbooks-promotion-seen"): any stored value counts as seen.
const PROMOTION_SEEN_STORAGE_KEY = 'jira-templates-promotion-seen'

export default function JiraTemplates() {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const isFreeLicense = useUserStore((s) => s.isFreeLicense)

  const list = useJiraTemplatesStore((s) => s.list)
  const listStatus = useJiraTemplatesStore((s) => s.listStatus)
  const integration = useJiraTemplatesStore((s) => s.integration)
  const integrationStatus = useJiraTemplatesStore((s) => s.integrationStatus)
  const fetchList = useJiraTemplatesStore((s) => s.fetchList)
  const fetchIntegration = useJiraTemplatesStore((s) => s.fetchIntegration)

  // ?tab=configuration deep-links to the integration form (used by the
  // "Integrations > Jira" sidebar entry); any other value means templates.
  const tab = searchParams.get('tab') === 'configuration' ? 'configuration' : 'templates'
  const setTab = (value) =>
    setSearchParams(value === 'configuration' ? { tab: value } : {}, {
      replace: true,
    })

  const [promotionSeen, setPromotionSeen] = useState(() =>
    Boolean(localStorage.getItem(PROMOTION_SEEN_STORAGE_KEY)),
  )
  const markPromotionSeen = () => {
    localStorage.setItem(PROMOTION_SEEN_STORAGE_KEY, 'true')
    setPromotionSeen(true)
  }

  useEffect(() => {
    fetchList()
    fetchIntegration()
  }, [fetchList, fetchIntegration])

  const loading =
    listStatus === 'loading' ||
    listStatus === 'idle' ||
    integrationStatus === 'loading' ||
    integrationStatus === 'idle'
  const showLoader = loading

  if (showLoader) {
    return <PageLoader h={400} />
  }

  if (listStatus === 'error' || integrationStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load Jira Templates." />
  }

  // Promotion gate: like other features, the full-page promotion replaces the
  // tabbed page while the org has no Jira integration — but only until its
  // primary action is clicked once, which persists a seen flag (mirroring the
  // legacy Runbooks Setup gate) and opens the page on the Configuration tab.
  if (!integration && !promotionSeen && tab !== 'configuration') {
    return (
      <FullBleed>
        <JiraPromotion
          onConfigure={() => {
            markPromotionSeen()
            setTab('configuration')
          }}
        />
      </FullBleed>
    )
  }

  const atFreeLimit = isFreeLicense && list.length >= 1
  // The Configuration tab has its own Confirm button: one filled button per view.
  const showCreate = Boolean(integration) && list.length > 0 && tab !== 'configuration'

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Jira Templates</Title>
          <Text size="md" c="dimmed">
            Set the fields of the Jira issues that Hoop opens for sessions.
          </Text>
        </Stack>
        {showCreate && (
          <Button pill
            onClick={() => navigate('/jira-templates/new')}
            disabled={atFreeLimit}
          >
            Create Jira template
          </Button>
        )}
      </Group>

      <Tabs value={tab} onChange={setTab}>
        <Tabs.List aria-label="Jira Templates tabs">
          <Tabs.Tab value="templates">Templates</Tabs.Tab>
          <Tabs.Tab value="configuration">Configuration</Tabs.Tab>
        </Tabs.List>

        <Tabs.Panel value="templates" pt="md">
          <TemplatesTab onGoConfiguration={() => setTab('configuration')} />
        </Tabs.Panel>
        <Tabs.Panel value="configuration" pt="md">
          <ConfigurationTab />
        </Tabs.Panel>
      </Tabs>
    </Stack>
  )
}
