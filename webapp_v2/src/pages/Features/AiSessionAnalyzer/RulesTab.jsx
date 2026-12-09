import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Box, Group, Stack } from '@mantine/core'
import { Network, Rotate3d } from 'lucide-react'
import AsyncValueFilter from '@/components/AsyncValueFilter'
import Button from '@/components/Button'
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
import {
  RULE_KIND_ANALYZER,
  TRAFFIC_AGENT,
  TRAFFIC_SIDECAR,
  newRulePath,
} from '@/utils/ruleTraffic'
import { useAiSessionAnalyzerStore } from './store'
import RuleListItem from './components/RuleListItem'
import AnalyzerEmptyState from './sections/AnalyzerEmptyState'
import FileAnalyzerRules, { FileAnalyzerRulesError } from './sections/FileAnalyzerRules'
import { fileRulesFor } from './useFileAnalyzerRules'
import List from '@/components/List'

// The empty state names what a rule reaches, for the rules the admin can create.
function ruleHint(traffics) {
  const targets = [
    traffics.includes(TRAFFIC_SIDECAR) && 'sidecar listeners',
    traffics.includes(TRAFFIC_AGENT) && 'Resource Roles',
  ].filter(Boolean)
  return `A rule tells AI Analyzer what to do with risky commands on your ${targets.join(' and ')}.`
}

// A sidecar rule reaches listeners, never a resource role, so each traffic has
// its own filter.
export default function RulesTab({ providerConfigured, onGoConfigure, newTraffics, fileRules: file }) {
  const navigate = useNavigate()

  const list = useAiSessionAnalyzerStore((s) => s.list)
  const sidecars = useSidecarStore((s) => s.sidecars)

  const traffic = useRuleTrafficFilter(RULE_KIND_ANALYZER)
  const { mixed, showAgentFilters, showSidecarFilter, matches } = traffic

  const [selectedRole, setSelectedRole] = useState(null)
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

  const filteredRules = useMemo(() => {
    let rules = list.filter(matches)
    if (target) {
      const names = boundRuleNames(sidecars, target, 'analyzer')
      rules = rules.filter((rule) => names.has(rule.name))
    }
    if (role) {
      rules = rules.filter((rule) => (rule.connection_names ?? []).includes(role.value))
    }
    return rules
  }, [list, matches, sidecars, target, role])

  // Config-file rules run on sidecar listeners only: an Agent traffic or a
  // resource role selection hides them, a sidecar/listener one narrows them.
  const visibleFileRules = useMemo(() => {
    if (role || traffic.selected === TRAFFIC_AGENT) return []
    return fileRulesFor(file.rules, target)
  }, [file.rules, role, target, traffic.selected])

  const activeFilterCount = (role ? 1 : 0) + (target ? 1 : 0) + (traffic.active ? 1 : 0)

  const goCreate = () =>
    navigate(newRulePath('/features/ai-session-analyzer/rules/new', newTraffics[0]))

  const fileError = file.error ? <FileAnalyzerRulesError onRetry={file.retry} /> : null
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
  if (list.length === 0 && file.rules.length > 0) {
    return <FileAnalyzerRules rules={file.rules} />
  }

  // While the list is empty the create menu sits here, not in the header.
  if (list.length === 0 && mixed) {
    return withNotice(
      <AnalyzerEmptyState
        traffics={newTraffics}
        title="No AI Analyzer rules yet"
        description={ruleHint(newTraffics)}
        action={
          <NewRuleButton
            traffics={newTraffics}
            onCreate={(kind) => navigate(newRulePath('/features/ai-session-analyzer/rules/new', kind))}
          >
            Create new rule
          </NewRuleButton>
        }
      />
    )
  }

  // Without a provider there is no model to grade sessions with, so the empty
  // state sends the admin to the Configure tab instead of the create form.
  if (list.length === 0) {
    return withNotice(
      <AnalyzerEmptyState
        traffics={newTraffics}
        title={
          providerConfigured
            ? 'No AI Analyzer rules yet'
            : 'AI Analyzer is not configured yet'
        }
        description={
          providerConfigured
            ? ruleHint(newTraffics)
            : 'Connect an AI provider, then create your first rule.'
        }
        action={
          providerConfigured ? (
            <Button onClick={goCreate}>Create new rule</Button>
          ) : (
            <Button onClick={onGoConfigure}>Configure AI Analyzer</Button>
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
      </Group>

      {filteredRules.length === 0 && visibleFileRules.length === 0 ? (
        <EmptyState
          compact
          title="No AI Analyzer rules match your filters"
          description={`Try clearing the ${activeFilterCount > 1 ? 'filters' : 'filter'} above.`}
        />
      ) : (
        filteredRules.length > 0 && (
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
        )
      )}

      {fileError}
      <FileAnalyzerRules rules={visibleFileRules} />
    </Stack>
  )
}
