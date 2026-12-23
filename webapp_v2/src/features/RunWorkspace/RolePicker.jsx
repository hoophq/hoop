import { useEffect, useMemo, useState } from 'react'
import { Box, Group, Image, Loader, VisuallyHidden } from '@mantine/core'
import { ChevronRight, Search } from 'lucide-react'
import Badge from '@/components/Badge'
import {
  SpotlightAction,
  SpotlightActionsList,
  SpotlightEmpty,
  SpotlightRoot,
  SpotlightSearch,
  createSpotlight,
} from '@/components/Spotlight'
import { useInfiniteScroll } from '@/hooks/useInfiniteScroll'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { useConnectionIconGetter } from '@/utils/connectionIcons'

export default function RolePicker({ opened, onClose, selectedName, onSelect, isValid }) {
  const [[store, picker]] = useState(createSpotlight)
  const roles = usePaginatedConnections({ pageSize: 50 })
  const iconFor = useConnectionIconGetter()
  const { ensureLoaded, reset } = roles

  useEffect(() => {
    if (opened) {
      ensureLoaded()
      picker.open()
    } else {
      reset()
      picker.close()
    }
  }, [opened, ensureLoaded, reset, picker])

  const valid = useMemo(() => roles.items.filter(isValid), [roles.items, isValid])
  const sentinel = useInfiniteScroll(roles.loadMore, roles.hasMore && !roles.loading)

  return (
    <SpotlightRoot
      store={store}
      shortcut={null}
      query={roles.searchValue}
      onQueryChange={roles.setSearch}
      onSpotlightClose={onClose}
      clearQueryOnClose={false}
    >
      <SpotlightSearch
        leftSection={<Search size={16} />}
        placeholder="Select or search a resource role"
        aria-label="Select or search a resource role"
        rightSection={
          <Badge tag fullLabel variant="light" color="gray">
            Resource Roles
          </Badge>
        }
        rightSectionWidth={140}
      />
      <SpotlightActionsList aria-label="Resource roles" pt="md">
        <VisuallyHidden role="status" aria-live="polite" aria-atomic="true">
          {valid.length > 0 ? `${valid.length} resource role${valid.length === 1 ? '' : 's'} found` : ''}
        </VisuallyHidden>
        {valid.map((role) => {
          const selected = role.name === selectedName
          return (
            <SpotlightAction
              key={role.id || role.name}
              label={role.name}
              description={role.status === 'offline' ? 'Offline' : undefined}
              leftSection={<Image src={iconFor(role)} w={16} h={16} fit="contain" alt="" />}
              rightSection={
                <Group gap="sm" wrap="nowrap">
                  {selected && (
                    <Badge tag variant="light" color="indigo">
                      Selected
                    </Badge>
                  )}
                  <ChevronRight size={16} aria-hidden />
                </Group>
              }
              aria-current={selected || undefined}
              onClick={() => onSelect(role)}
            />
          )
        })}
        {!roles.loading && !roles.hasMore && valid.length === 0 && (
          <SpotlightEmpty role="status">No resource roles found</SpotlightEmpty>
        )}
        {roles.loading && (
          <Group justify="center" py="sm">
            <Loader size="xs" />
          </Group>
        )}
        <Box ref={sentinel} h={1} />
      </SpotlightActionsList>
    </SpotlightRoot>
  )
}
