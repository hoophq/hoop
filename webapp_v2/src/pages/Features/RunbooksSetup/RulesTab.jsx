import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Group, Stack, Text } from '@mantine/core'
import { Rotate3d } from 'lucide-react'
import AsyncValueFilter from '@/components/AsyncValueFilter'
import Button from '@/components/Button'
import List from '@/components/List'
import PageLoader from '@/components/PageLoader'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import EmptyState from '@/layout/EmptyState'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { docsUrl } from '@/utils/docsUrl'
import { NEW_RULE_PATH, editRulePath, rulesForConnection } from './helpers'
import { useRunbooksSetupStore } from './store'
import classes from './RulesTab.module.css'

// One row of the rules list: a List.Row, so List draws the border, the
// corners and the line between rows.
function RuleListItem({ rule, onConfigure }) {
  return (
    <List.Row>
      <List.Cell>
        <Text fw={600} className={classes.name}>
          {rule.name}
        </Text>
        {rule.description && (
          <Text size="xs" c="dimmed" lineClamp={2}>
            {rule.description}
          </Text>
        )}
      </List.Cell>
      <List.Cell>
        <Button variant="secondary" size="sm" onClick={() => onConfigure(rule.id)}>
          Configure
        </Button>
      </List.Cell>
    </List.Row>
  )
}

export default function RulesTab() {
  const navigate = useNavigate()
  const rules = useRunbooksSetupStore((s) => s.rules)
  const rulesStatus = useRunbooksSetupStore((s) => s.rulesStatus)

  const [selectedRole, setSelectedRole] = useState(null)
  const roleFilter = usePaginatedConnections({ pageSize: 50 })
  const getIconUrl = useConnectionIconGetter()

  // Rules name their Resource Roles, so the filter value is the name.
  const roleOptions = useMemo(
    () =>
      roleFilter.items.map((connection) => ({
        value: connection.name,
        label: connection.name,
        iconUrl: getIconUrl(connection),
      })),
    [roleFilter.items, getIconUrl],
  )

  const filteredRules = useMemo(
    () => rulesForConnection(rules, selectedRole?.value),
    [rules, selectedRole],
  )

  if (rulesStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load Runbooks rules." />
  }

  // A revisit renders the rules it has while they refresh.
  if ((rulesStatus === 'idle' || rulesStatus === 'loading') && rules.length === 0) {
    return <PageLoader h={300} />
  }

  if (rules.length === 0) {
    return (
      <EmptyState
        title="No Runbooks rules yet"
        description="Create a rule to choose which Runbooks each Resource Role and user group can run."
        action={{ label: 'Create new Runbooks rule', onClick: () => navigate(NEW_RULE_PATH) }}
        docsUrl={docsUrl.features.runbooks}
        docsLabel="Runbooks documentation"
      />
    )
  }

  return (
    <Stack gap="lg">
      <Group gap="sm">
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
      </Group>

      {filteredRules.length === 0 ? (
        <EmptyState
          compact
          title="No Runbooks rules match your filters"
          description="Try clearing the filter above."
        />
      ) : (
        <List>
          {filteredRules.map((rule) => (
            <RuleListItem
              key={rule.id}
              rule={rule}
              onConfigure={(id) => navigate(editRulePath(id))}
            />
          ))}
        </List>
      )}
    </Stack>
  )
}
