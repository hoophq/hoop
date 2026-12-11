import { useEffect } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Box, Group, Stack, Text, Title } from '@mantine/core'
import FreeLicenseCallout from '@/components/FreeLicenseCallout'
import NewRuleButton from '@/components/NewRuleButton'
import PageLoader from '@/components/PageLoader'
import { useNewRuleTraffics } from '@/hooks/useNewRuleTraffics'
import { useRuleTraffics } from '@/modes'
import { useUserStore } from '@/stores/useUserStore'
import { TRAFFIC_AGENT, newRulePath } from '@/utils/ruleTraffic'
import { useAiSessionAnalyzerStore } from './store'
import { useFileAnalyzerRules } from './useFileAnalyzerRules'
import { FREE_LICENSE_LIMIT_MESSAGE } from './helpers'
import RulesTab from './RulesTab'
import SidecarAnalyzers from './sections/SidecarAnalyzers'

// ConfigureTab comes from Router.jsx: an un-prefixed page cannot import a
// Gateway* file.
export default function AiSessionAnalyzer({ ConfigureTab }) {
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()

  const isFreeLicense = useUserStore((s) => s.isFreeLicense)
  const traffics = useRuleTraffics()
  const mixed = traffics.length > 1
  const newTraffics = useNewRuleTraffics()

  const list = useAiSessionAnalyzerStore((s) => s.list)
  const listStatus = useAiSessionAnalyzerStore((s) => s.listStatus)
  const provider = useAiSessionAnalyzerStore((s) => s.provider)
  const providerStatus = useAiSessionAnalyzerStore((s) => s.providerStatus)
  const providerChecked = useAiSessionAnalyzerStore((s) => s.providerChecked)
  const fetchList = useAiSessionAnalyzerStore((s) => s.fetchList)
  const fetchProvider = useAiSessionAnalyzerStore((s) => s.fetchProvider)
  const fileRules = useFileAnalyzerRules()

  const tab = searchParams.get('tab') === 'configure' ? 'configure' : 'rules'
  const setTab = (value) =>
    setSearchParams(value === 'configure' ? { tab: value } : {}, { replace: true })

  useEffect(() => {
    fetchList()
    fetchProvider()
  }, [fetchList, fetchProvider])

  // A failed load leaves the list empty, which would otherwise fall through to
  // the empty state and tell an admin they have no rules configured.
  // First load only: a revisit renders the cached list while it refreshes.
  // A provider retry keeps Rules, but Configure waits for the read: its form
  // would start from the default and overwrite the saved provider.
  const pending = (status) => status === 'idle' || status === 'loading'
  const providerPending = pending(providerStatus) && !provider && (!providerChecked || tab === 'configure')
  if ((pending(listStatus) && list.length === 0) || providerPending) {
    return <PageLoader h={300} />
  }

  // A failed provider read keeps the page: sidecar rules do not need it. A
  // cached provider counts only while its last read succeeded.
  const providerError = providerStatus === 'error'
  const providerUnknown = providerStatus !== 'success'
  const providerOk = Boolean(provider) && !providerUnknown
  if (listStatus === 'error' || (providerError && tab === 'configure')) {
    return <PageLoader error h={300} message="Failed to load AI Analyzer." />
  }

  // Free-plan parity with Guardrails and Live Data Masking: one rule per org.
  const atFreeLimit = isFreeLicense && list.length >= 1

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>AI Analyzer</Title>
          <Text size="md" c="dimmed">
            Score session risk with AI and block or route risky commands.
          </Text>
        </Stack>
        {tab === 'rules' && (list.length > 0 || fileRules.rules.length > 0 || fileRules.unknown) && (
          <NewRuleButton
            traffics={newTraffics}
            onCreate={(kind) => navigate(newRulePath('/features/ai-session-analyzer/rules/new', kind))}
            disabled={atFreeLimit}
            blocked={
              providerOk
                ? undefined
                : { [TRAFFIC_AGENT]: providerUnknown ? 'Could not load the provider' : 'Configure the provider first' }
            }
          >
            Create new rule
          </NewRuleButton>
        )}
      </Group>

      {atFreeLimit && (
        <FreeLicenseCallout message={FREE_LICENSE_LIMIT_MESSAGE} variant="limit" />
      )}

      {tab === 'configure' ? (
        <Box>
          <ConfigureTab onSaved={() => setTab('rules')} mixed={mixed} />
          <SidecarAnalyzers />
        </Box>
      ) : (
        <RulesTab
          providerConfigured={providerOk}
          providerError={providerUnknown}
          onRetryProvider={fetchProvider}
          onGoConfigure={() => setTab('configure')}
          newTraffics={newTraffics}
          fileRules={fileRules}
        />
      )}
    </Stack>
  )
}
