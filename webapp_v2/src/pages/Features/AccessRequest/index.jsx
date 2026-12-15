import { useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Box, Group, Stack, Text, Title } from '@mantine/core'
import { ListCheck, ListTodo, ListVideo, Rotate3d, Settings2 } from 'lucide-react'
import AsyncValueFilter from '@/components/AsyncValueFilter'
import Button from '@/components/Button'
import FreeLicenseCallout from '@/components/FreeLicenseCallout'
import PageLoader from '@/components/PageLoader'
import ValueFilter from '@/components/ValueFilter'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import EmptyState from '@/layout/EmptyState'
import FeatureEmptyState from '@/layout/FeatureEmptyState'
import { useUserStore } from '@/stores/useUserStore'
import { docsUrl } from '@/utils/docsUrl'
import { useAccessRequestStore } from './store'
import { filterRules } from './helpers'
import { FREE_LICENSE_MESSAGE, NEW_PATH, UPGRADE_PLAN_PATH, EDIT_PATH } from './constants'
import RuleListItem from './components/RuleListItem'
import List from '@/components/List'

const CREATE_LABEL = 'Create Approval rule'

// DES-259: the points of the former promotion, shown in the empty state.
const VALUE_POINTS = [
  {
    icon: ListTodo,
    title: 'Just-in-time access',
    description: 'Request access to a resource for a set time. Access ends when the time runs out.',
  },
  {
    icon: ListCheck,
    title: 'Multi-level approvals',
    description: 'Require one or more approver groups. A command runs only after every group approves.',
  },
  {
    icon: Settings2,
    title: 'Notifications and audit',
    description: 'Approvers get a notification in Slack and other channels. Each decision is recorded for audit.',
  },
]

export default function AccessRequest() {
  const navigate = useNavigate()

  const rules = useAccessRequestStore((s) => s.rules)
  const rulesStatus = useAccessRequestStore((s) => s.rulesStatus)
  const attributes = useAccessRequestStore((s) => s.attributes)
  const fetchRules = useAccessRequestStore((s) => s.fetchRules)
  const fetchAttributes = useAccessRequestStore((s) => s.fetchAttributes)

  const isFreeLicense = useUserStore((s) => s.isFreeLicense)

  const [selectedRole, setSelectedRole] = useState(null)
  const [selectedAttribute, setSelectedAttribute] = useState(null)

  const roleFilter = usePaginatedConnections({ pageSize: 50 })

  useEffect(() => {
    fetchRules()
    fetchAttributes()
  }, [fetchRules, fetchAttributes])

  // `/attributes` is the authoritative list, but every rule also carries the
  // attributes bound to it. The union keeps the filter working when that
  // request fails — `rulesForAttribute` already falls back to the rule's own
  // copy, so a failed load costs nothing but the attributes no rule uses,
  // which match nothing anyway.
  const attributeFilterValues = useMemo(() => {
    const names = new Set(attributes.map((a) => a.name))
    for (const rule of rules) {
      for (const name of rule.attributes ?? []) names.add(name)
    }
    return [...names].sort((a, b) => a.localeCompare(b))
  }, [attributes, rules])

  // Rules reference resource roles by name, so the filter matches on the
  // option's label rather than the connection id it carries.
  const filteredRules = useMemo(
    () =>
      filterRules(rules, {
        attributes,
        roleName: selectedRole?.label,
        attributeName: selectedAttribute,
      }),
    [rules, attributes, selectedRole, selectedAttribute],
  )

  const atFreeLimit = isFreeLicense && rules.length >= 1
  const activeFilterCount = (selectedRole ? 1 : 0) + (selectedAttribute ? 1 : 0)

  const goCreate = () => navigate(NEW_PATH)

  // A failed load leaves the list empty, which would otherwise fall through to
  // the empty state and tell an admin they have no rules configured.
  // First load only: a revisit renders the cached rules while they refresh.
  if ((rulesStatus === 'idle' || rulesStatus === 'loading') && rules.length === 0) {
    return <PageLoader h={300} />
  }

  if (rulesStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load access request rules." />
  }

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Approval rules</Title>
          <Text size="md" c="dimmed">
            Choose which Resource Roles need an approval before access.
          </Text>
        </Stack>
        {rules.length > 0 && (
          // At the free-plan limit the button sells the upgrade instead of
          // opening a form the gateway would reject.
          <Button pill onClick={atFreeLimit ? () => navigate(UPGRADE_PLAN_PATH) : goCreate}>
            {CREATE_LABEL}
          </Button>
        )}
      </Group>

      {isFreeLicense && (
        <FreeLicenseCallout
          message={FREE_LICENSE_MESSAGE}
          variant={atFreeLimit ? 'limit' : 'info'}
        />
      )}

      {rules.length === 0 ? (
        <FeatureEmptyState
          title="No Approval rules yet"
          description="Create a rule to require an approval before access."
          points={VALUE_POINTS}
          action={<Button onClick={goCreate}>{CREATE_LABEL}</Button>}
          docsUrl={docsUrl.features.accessRequests}
          docsLabel="Approval rules documentation"
        />
      ) : (
        <>
          <Group gap="sm">
            <AsyncValueFilter
              icon={Rotate3d}
              label="Resource Role"
              placeholder="Search Resource Roles"
              selected={selectedRole}
              onSelect={setSelectedRole}
              onClear={() => setSelectedRole(null)}
              options={roleFilter.options}
              loading={roleFilter.loading}
              hasMore={roleFilter.hasMore}
              onLoadMore={roleFilter.loadMore}
              searchValue={roleFilter.searchValue}
              onSearchChange={roleFilter.setSearch}
              onOpen={roleFilter.ensureLoaded}
            />
            <ValueFilter
              icon={ListVideo}
              label="Attribute"
              values={attributeFilterValues}
              selected={selectedAttribute}
              onSelect={setSelectedAttribute}
              onClear={() => setSelectedAttribute(null)}
            />
          </Group>

          {filteredRules.length === 0 ? (
            <EmptyState
              compact
              title="No Approval rules match your filters"
              description={`Try clearing the ${activeFilterCount > 1 ? 'filters' : 'filter'} above.`}
            />
          ) : (
            <List>
              {filteredRules.map((rule) => (
                <RuleListItem
                  key={rule.name}
                  rule={rule}
                  onConfigure={(name) =>
                    navigate(`${EDIT_PATH}/${encodeURIComponent(name)}`)
                  }
                />
              ))}
            </List>
          )}
        </>
      )}
    </Stack>
  )
}
