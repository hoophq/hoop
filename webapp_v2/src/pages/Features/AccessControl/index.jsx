import { useCallback, useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import { Rotate3d, Search } from 'lucide-react'
import AsyncValueFilter from '@/components/AsyncValueFilter'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import Pagination from '@/components/Pagination'
import TextInput from '@/components/TextInput'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import EmptyState from '@/layout/EmptyState'
import FullBleed from '@/layout/FullBleed'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { docsUrl } from '@/utils/docsUrl'
import { showSnackbar } from '@/utils/snackbar'
import { useAccessControlStore } from './store'
import {
  GROUPS_PAGE_SIZE,
  allGroups,
  groupsWithPermissions,
  matchesGroupName,
  pageCount,
  pageSlice,
  usersByGroup,
} from './helpers'
import AccessControlPromotion from './components/AccessControlPromotion'
import GroupListItem from './components/GroupListItem'
import List from '@/components/List'

export default function AccessControl() {
  const navigate = useNavigate()

  const plugin = useAccessControlStore((s) => s.plugin)
  const pluginStatus = useAccessControlStore((s) => s.pluginStatus)
  const groups = useAccessControlStore((s) => s.groups)
  const groupsStatus = useAccessControlStore((s) => s.groupsStatus)
  const users = useAccessControlStore((s) => s.users)
  const usersStatus = useAccessControlStore((s) => s.usersStatus)
  const connectionsById = useAccessControlStore((s) => s.connectionsById)
  const submitting = useAccessControlStore((s) => s.submitting)
  const fetchPlugin = useAccessControlStore((s) => s.fetchPlugin)
  const fetchGroups = useAccessControlStore((s) => s.fetchGroups)
  const fetchUsers = useAccessControlStore((s) => s.fetchUsers)
  const fetchConnections = useAccessControlStore((s) => s.fetchConnections)
  const installPlugin = useAccessControlStore((s) => s.installPlugin)

  const [selectedRole, setSelectedRole] = useState(null)
  const [nameSearch, setNameSearch] = useState('')
  const [page, setPage] = useState(1)

  const roleFilter = usePaginatedConnections({ pageSize: 50 })
  const getConnectionIcon = useConnectionIconGetter()

  useEffect(() => {
    fetchPlugin()
    fetchGroups()
    fetchUsers()
  }, [fetchPlugin, fetchGroups, fetchUsers])

  const pluginConnections = plugin?.connections

  // The plugin resolves each association's name but not its subtype, which is
  // what picks the type icon. Each expanded group asks for its visible page.
  const getIconUrl = useCallback(
    (id) => getConnectionIcon(connectionsById[id]),
    [connectionsById, getConnectionIcon],
  )

  const permissions = useMemo(
    () => groupsWithPermissions(pluginConnections),
    [pluginConnections],
  )
  const groupNames = useMemo(
    () => allGroups(groups, pluginConnections),
    [groups, pluginConnections],
  )

  const members = useMemo(() => usersByGroup(users), [users])

  const processedGroups = useMemo(
    () =>
      groupNames
        .filter((name) => matchesGroupName(name, nameSearch))
        .filter(
          (name) =>
            !selectedRole ||
            (permissions[name] ?? []).some((c) => c.id === selectedRole.value),
        )
        .map((name) => ({
          name,
          connections: permissions[name] ?? [],
          users: members[name] ?? [],
        })),
    [groupNames, nameSearch, permissions, selectedRole, members],
  )
  const visibleGroups = pageSlice(processedGroups, page, GROUPS_PAGE_SIZE)
  const groupPages = pageCount(processedGroups.length, GROUPS_PAGE_SIZE)

  const selectRole = (role) => {
    setSelectedRole(role)
    setPage(1)
  }

  const searchName = (term) => {
    setNameSearch(term)
    setPage(1)
  }

  const goCreate = () => navigate('/features/access-control/new')

  const handleActivate = async () => {
    const { ok, error } = await installPlugin()
    if (ok) {
      showSnackbar({ level: 'success', text: 'Access Control activated.' })
    } else {
      showSnackbar({
        level: 'error',
        text: error?.response?.data?.message || 'Failed to activate Access Control.',
      })
    }
  }

  // A failed load leaves both lists empty, which would otherwise fall through
  // to the empty state and tell an admin they have no groups configured.
  // First load only: a revisit renders the cached groups while they refresh.
  // Users gate it too, so no row shows "0 users" before they arrive.
  const pending = (status) => status === 'idle' || status === 'loading'
  if (
    (pending(pluginStatus) && !plugin) ||
    (pending(groupsStatus) && groups.length === 0) ||
    (pluginStatus === 'success' && pending(usersStatus) && users.length === 0)
  ) {
    return <PageLoader h={300} />
  }

  if (pluginStatus === 'error' || groupsStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load access control." />
  }

  // The plugin gates the whole feature: until it is enabled every user reaches
  // every resource role, so there is nothing to list.
  if (pluginStatus === 'not-installed') {
    return (
      <FullBleed>
        <AccessControlPromotion onActivate={handleActivate} activating={submitting} />
      </FullBleed>
    )
  }

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Access Control</Title>
          <Text size="md" c="dimmed">
            Choose which user groups can access each Resource Role.
          </Text>
        </Stack>
        {groupNames.length > 0 && <Button pill onClick={goCreate}>Create group</Button>}
      </Group>

      {groupNames.length === 0 ? (
        <EmptyState
          title="No Access Control groups yet"
          description="Create a group to choose who can access each Resource Role."
          action={{ label: 'Create group', onClick: goCreate }}
          docsUrl={docsUrl.features.accessControl}
          docsLabel="Access Control documentation"
        />
      ) : (
        <>
          <Group gap="sm">
            <TextInput
              aria-label="Search by group name"
              placeholder="Search by group name"
              value={nameSearch}
              onChange={(e) => searchName(e.currentTarget.value)}
              leftSection={<Search size={16} />}
              w={280}
            />
            <AsyncValueFilter
              icon={Rotate3d}
              label="Resource Roles"
              placeholder="Search Resource Roles"
              selected={selectedRole}
              onSelect={selectRole}
              onClear={() => selectRole(null)}
              options={roleFilter.options}
              loading={roleFilter.loading}
              hasMore={roleFilter.hasMore}
              onLoadMore={roleFilter.loadMore}
              searchValue={roleFilter.searchValue}
              onSearchChange={roleFilter.setSearch}
              onOpen={roleFilter.ensureLoaded}
            />
          </Group>

          {processedGroups.length === 0 ? (
            <EmptyState
              compact
              title="No groups match your filters"
              description="Try changing the search or the Resource Roles filter."
            />
          ) : (
            <Stack gap="md">
              <List>
                {visibleGroups.map((group) => (
                  <GroupListItem
                    key={group.name}
                    group={group}
                    usersFailed={usersStatus === 'error'}
                    getIconUrl={getIconUrl}
                    onShowConnections={fetchConnections}
                    onConfigure={(name) =>
                      navigate(
                        `/features/access-control/edit?group=${encodeURIComponent(name)}`,
                      )
                    }
                    onConfigureConnection={(name) =>
                      navigate(`/roles/${encodeURIComponent(name)}/configure`)
                    }
                  />
                ))}
              </List>
              {groupPages > 1 && (
                <Pagination total={groupPages} value={page} onChange={setPage} />
              )}
            </Stack>
          )}
        </>
      )}
    </Stack>
  )
}
