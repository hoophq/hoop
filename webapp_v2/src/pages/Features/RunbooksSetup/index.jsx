import { useEffect, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import Tabs from '@/components/Tabs'
import FullBleed from '@/layout/FullBleed'
import { NEW_RULE_PATH } from './helpers'
import { useRunbooksSetupStore } from './store'
import RulesTab from './RulesTab'
import ConfigurationsTab from './ConfigurationsTab'
import RunbooksPromotion from './sections/RunbooksPromotion'

// The key the CLJS page writes: an admin who saw the promotion there skips it here.
const PROMOTION_SEEN_STORAGE_KEY = 'runbooks-promotion-seen'

export default function RunbooksSetup() {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()

  const rules = useRunbooksSetupStore((s) => s.rules)
  const rulesStatus = useRunbooksSetupStore((s) => s.rulesStatus)
  const configurationStatus = useRunbooksSetupStore((s) => s.configurationStatus)
  const fetchRules = useRunbooksSetupStore((s) => s.fetchRules)
  const fetchConfiguration = useRunbooksSetupStore((s) => s.fetchConfiguration)

  // ?tab=configurations is the link the CLJS runner opens.
  const tab = searchParams.get('tab') === 'configurations' ? 'configurations' : 'rules'
  const setTab = (value) =>
    setSearchParams(value === 'configurations' ? { tab: value } : {}, { replace: true })

  const [promotionSeen, setPromotionSeen] = useState(() =>
    Boolean(localStorage.getItem(PROMOTION_SEEN_STORAGE_KEY)),
  )

  useEffect(() => {
    fetchRules()
    fetchConfiguration()
  }, [fetchRules, fetchConfiguration])

  const pending = (status) => status === 'idle' || status === 'loading'
  // A revisit renders the rules it has while they refresh.
  if ((pending(rulesStatus) && rules.length === 0) || pending(configurationStatus)) {
    return <PageLoader h={400} />
  }

  if (rulesStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load Runbooks rules." />
  }

  // A new org starts with a demo repository, so the promotion shows once per
  // browser, as in CLJS. A deep link to the Configurations tab skips it.
  if (!promotionSeen && tab !== 'configurations') {
    return (
      <FullBleed>
        <RunbooksPromotion
          onConfigure={() => {
            localStorage.setItem(PROMOTION_SEEN_STORAGE_KEY, 'true')
            setPromotionSeen(true)
          }}
        />
      </FullBleed>
    )
  }

  // The Configurations tab has its own Save: one filled button per view.
  const showCreate = rules.length > 0 && tab === 'rules'

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Runbooks Setup</Title>
          <Text size="md" c="dimmed">
            Connect the Git repositories that hold your Runbooks and choose who runs them on each Resource Role.
          </Text>
        </Stack>
        {showCreate && (
          <Button pill onClick={() => navigate(NEW_RULE_PATH)}>
            Create Runbooks rule
          </Button>
        )}
      </Group>

      <Tabs value={tab} onChange={setTab}>
        <Tabs.List aria-label="Runbooks Setup tabs">
          <Tabs.Tab value="rules">Runbooks rules</Tabs.Tab>
          <Tabs.Tab value="configurations">Configurations</Tabs.Tab>
        </Tabs.List>

        <Tabs.Panel value="rules" pt="md">
          <RulesTab />
        </Tabs.Panel>
        <Tabs.Panel value="configurations" pt="md">
          <ConfigurationsTab />
        </Tabs.Panel>
      </Tabs>
    </Stack>
  )
}
