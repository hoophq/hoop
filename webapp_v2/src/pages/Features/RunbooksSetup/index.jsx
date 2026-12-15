import { useEffect, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import Button from '@/components/Button'
import Tabs from '@/components/Tabs'
import FullBleed from '@/layout/FullBleed'
import { useUserStore } from '@/stores/useUserStore'
import { NEW_RULE_PATH } from './helpers'
import { useRunbooksSetupStore } from './store'
import RulesTab from './RulesTab'
import ConfigurationsTab from './ConfigurationsTab'
import RunbooksPromotion from './sections/RunbooksPromotion'

// Per user, unlike the CLJS key (runbooks-promotion-seen), which one user sets for all.
const PROMOTION_SEEN_STORAGE_KEY = 'runbooks-promotion-seen'

export default function RunbooksSetup() {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()

  const rules = useRunbooksSetupStore((s) => s.rules)
  const rulesStatus = useRunbooksSetupStore((s) => s.rulesStatus)
  const fetchRules = useRunbooksSetupStore((s) => s.fetchRules)
  const fetchConfiguration = useRunbooksSetupStore((s) => s.fetchConfiguration)
  const userId = useUserStore((s) => s.user?.id)

  // ?tab=configurations is the link the CLJS runner opens.
  const tab = searchParams.get('tab') === 'configurations' ? 'configurations' : 'rules'
  const setTab = (value) =>
    setSearchParams(value === 'configurations' ? { tab: value } : {}, { replace: true })

  const promotionKey = `${PROMOTION_SEEN_STORAGE_KEY}:${userId ?? ''}`
  // Kept per key, so a different person in this tab reads their own choice.
  const [seenKeys, setSeenKeys] = useState({})
  const promotionSeen = Boolean(seenKeys[promotionKey] || localStorage.getItem(promotionKey))

  useEffect(() => {
    fetchRules()
    fetchConfiguration()
  }, [fetchRules, fetchConfiguration])

  // A new org starts with a demo repository, so the promotion shows once per
  // user and browser. A deep link to the Configurations tab skips it.
  if (!promotionSeen && tab !== 'configurations') {
    return (
      <FullBleed>
        <RunbooksPromotion
          onConfigure={() => {
            localStorage.setItem(promotionKey, 'true')
            setSeenKeys((seen) => ({ ...seen, [promotionKey]: true }))
          }}
        />
      </FullBleed>
    )
  }

  // The Configurations tab has its own Save: one filled button per view.
  const showCreate = rules.length > 0 && rulesStatus !== 'error' && tab === 'rules'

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
