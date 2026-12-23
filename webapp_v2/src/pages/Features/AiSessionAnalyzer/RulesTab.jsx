import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Box, Group, Stack } from '@mantine/core'
import { ListVideo, Network, Rotate3d } from 'lucide-react'
import AsyncValueFilter from '@/components/AsyncValueFilter'
import SidecarListenerFilter from '@/components/SidecarListenerFilter'
import ValueFilter from '@/components/ValueFilter'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { useRuleTrafficFilter } from '@/hooks/useRuleTrafficFilter'
import EmptyState from '@/layout/EmptyState'
import PageLoader from '@/components/PageLoader'
import NewRuleButton from '@/components/NewRuleButton'
import { boundRuleNames } from '@/pages/Sidecars/config'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { RULE_KIND_ANALYZER, TRAFFIC_AGENT, newRulePath } from '@/utils/ruleTraffic'
import { needsProviderFirst, rolesInScope, ruleHint } from './helpers'
import { useAiSessionAnalyzerStore } from './store'
import RuleListItem from './components/RuleListItem'
import AnalyzerEmptyState from './sections/AnalyzerEmptyState'
import FileAnalyzerRules, {
  FileAnalyzerRulesError,
  FileAnalyzerRulesUnreported,
} from './sections/FileAnalyzerRules'
import AttributesLoadError from './sections/AttributesLoadError'
import ProviderLoadError from './sections/ProviderLoadError'
import { fileRulesFor } from './useFileAnalyzerRules'
import List from '@/components/List'

// A sidecar rule reaches listeners, never a resource role, so each traffic has
// its own filter.
export default function RulesTab({
  providerConfigured,
  providerError,
  onRetryProvider,
  onGoConfigure,
  newTraffics,
  fileRules: file,
}) {
  const navigate = useNavigate()

  const list = useAiSessionAnalyzerStore((s) => s.list)
  const attributes = useAiSessionAnalyzerStore((s) => s.attributes)
  const attributesFailed = useAiSessionAnalyzerStore((s) => s.attributesStatus === 'error')
  const fetchAttributes = useAiSessionAnalyzerStore((s) => s.fetchAttributes)
  const sidecars = useSidecarStore((s) => s.sidecars)

  const traffic = useRuleTrafficFilter(RULE_KIND_ANALYZER)
  const { mixed, showAgentFilters, showSidecarFilter, matches } = traffic

  const [selectedRole, setSelectedRole] = useState(null)
  const [selectedAttribute, setSelectedAttribute] = useState(null)
  const [selectedTarget, setSelectedTarget] = useState(null)
  const roleFilter = usePaginatedConnections({ pageSize: 50 })
  const getIconUrl = useConnectionIconGetter()

  // Rules reference resource roles by name, so the filter is keyed by name too
  // and its value can be compared with `connection_names` directly.
  const roleOptions = useMemo(
    () =>
      roleFilter.items.map((connection) => ({
        value: connection.name,
        label: connection.name,
        iconUrl: getIconUrl(connection),
      })),
    [roleFilter.items, getIconUrl],
  )

  const target = showSidecarFilter ? selectedTarget : null
  const role = showAgentFilters ? selectedRole : null
  const attribute = showAgentFilters ? selectedAttribute : null

  useEffect(() => {
    if (showAgentFilters) fetchAttributes()
  }, [showAgentFilters, fetchAttributes])

  const filteredRules = useMemo(() => {
    let rules = list.filter(matches)
    if (target) {
      const names = boundRuleNames(sidecars, target, 'analyzer')
      rules = rules.filter((rule) => names.has(rule.name))
    }
    if (role) {
      rules = rules.filter((rule) =>
        rolesInScope(rule.connection_names, rule.attributes, attributes).includes(role.value),
      )
    }
    if (attribute) {
      rules = rules.filter((rule) => (rule.attributes ?? []).includes(attribute))
    }
    return rules
  }, [list, matches, sidecars, target, role, attribute, attributes])

  // Config-file rules run on sidecar listeners only: an Agent traffic or a
  // resource role or attribute selection hides them, a sidecar/listener one narrows them.
  const visibleFileRules = useMemo(() => {
    if (role || attribute || traffic.selected === TRAFFIC_AGENT) return []
    return fileRulesFor(file.rules, target)
  }, [file.rules, role, attribute, target, traffic.selected])

  const activeFilterCount = (role ? 1 : 0) + (attribute ? 1 : 0) + (target ? 1 : 0) + (traffic.active ? 1 : 0)

  const goCreate = () =>
    navigate(newRulePath('/features/ai-session-analyzer/rules/new', newTraffics[0]))

  const fileError = (
    <>
      {providerError && <ProviderLoadError onRetry={onRetryProvider} />}
      {file.error && <FileAnalyzerRulesError onRetry={file.retry} />}
      {file.unreported > 0 && <FileAnalyzerRulesUnreported count={file.unreported} />}
    </>
  )
  // An agent rule needs the provider: unknown while its read fails.
  const agentBlocked = providerError ? 'Could not load the provider' : 'Configure the provider first'
  const withNotice = (emptyState) => (
    <Stack gap="xl">
      {fileError}
      {emptyState}
    </Stack>
  )

  // No Hoop rule yet: wait for the first sidecar read before saying so, since
  // a config-file rule may be in effect.
  if (list.length === 0 && file.pending) return <PageLoader h={300} />

  // Rules a sidecar sets in its config file are in effect, so they take the
  // empty state's place. The create button sits in the header then.
  // Config-file rules that cannot be listed may be in effect: no explainer
  // or Configure prompt, only the notices.
  if (list.length === 0 && file.rules.length === 0 && file.unknown) return withNotice(null)

  if (list.length === 0 && file.rules.length > 0) {
    return withNotice(<FileAnalyzerRules rules={file.rules} />)
  }

  // Agent rules need the gateway provider; sidecar rules do not. With only agent
  // rules to create and no provider, the empty state sends the admin to Configure.
  if (list.length === 0) {
    const agentOnly = needsProviderFirst(newTraffics)
    const needsProvider = !providerConfigured && !providerError && agentOnly
    if (needsProvider) {
      return withNotice(
        <AnalyzerEmptyState
          traffics={newTraffics}
          title="AI Analyzer is not configured yet"
          description="Connect an AI provider, then create your first rule."
          action={{ label: 'Configure AI Analyzer', onClick: onGoConfigure }}
        />
      )
    }
    // While the list is empty the create menu sits here, not in the header.
    return withNotice(
      <AnalyzerEmptyState
        traffics={newTraffics}
        title="No AI Analyzer rules yet"
        description={ruleHint(newTraffics)}
        action={
          mixed ? (
            <NewRuleButton
              pill={false}
              traffics={newTraffics}
              onCreate={(kind) => navigate(newRulePath('/features/ai-session-analyzer/rules/new', kind))}
              blocked={providerConfigured ? undefined : { [TRAFFIC_AGENT]: agentBlocked }}
            >
              Create new rule
            </NewRuleButton>
          ) : (
            { label: 'Create new rule', onClick: goCreate, disabled: providerError && agentOnly }
          )
        }
      />
    )
  }

  return (
    <Stack gap="lg">
      <Group gap="sm">
        {traffic.showTrafficFilter && <ValueFilter icon={Network} {...traffic.filterProps} />}
        {showSidecarFilter && (
          <SidecarListenerFilter
            reportedListeners
            selected={selectedTarget}
            onSelect={setSelectedTarget}
            onClear={() => setSelectedTarget(null)}
          />
        )}
        {showAgentFilters && (
          <AsyncValueFilter
            icon={Rotate3d}
            label="Resource Role"
            placeholder="Search Resource Roles"
            selected={selectedRole}
            onSelect={setSelectedRole}
            onClear={() => setSelectedRole(null)}
            options={roleOptions}
            loading={roleFilter.loading}
            hasMore={roleFilter.hasMore}
            onLoadMore={roleFilter.loadMore}
            searchValue={roleFilter.searchValue}
            onSearchChange={roleFilter.setSearch}
            onOpen={roleFilter.ensureLoaded}
          />
        )}
        {showAgentFilters && (
          <ValueFilter
            icon={ListVideo}
            label="Attribute"
            values={attributes.map((a) => a.name)}
            selected={selectedAttribute}
            onSelect={setSelectedAttribute}
            onClear={() => setSelectedAttribute(null)}
          />
        )}
      </Group>

      {showAgentFilters && attributesFailed && <AttributesLoadError onRetry={fetchAttributes} />}

      {/* Here the list has rules, so an empty result means the filters hid them.
          When a config-file rule still matches, it shows alone. */}
      {filteredRules.length === 0 && visibleFileRules.length > 0 ? null : filteredRules.length === 0 ? (
        <EmptyState
          compact
          title="No AI Analyzer rules match your filters"
          description={`Try clearing the ${activeFilterCount > 1 ? 'filters' : 'filter'} above.`}
        />
      ) : (
        <List>
          {filteredRules.map((rule) => (
            <RuleListItem
              key={rule.id ?? rule.name}
              rule={rule}
              traffic={traffic.trafficOf(rule)}
              onConfigure={(name) =>
                navigate(
                  `/features/ai-session-analyzer/rules/edit/${encodeURIComponent(name)}`,
                )
              }
            />
          ))}
        </List>
      )}

      {fileError}
      <FileAnalyzerRules rules={visibleFileRules} />
    </Stack>
  )
}
