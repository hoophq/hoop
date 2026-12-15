import { useEffect, useMemo } from 'react'
import { Box, Group, Image, Loader, ScrollArea, Stack, Text, UnstyledButton } from '@mantine/core'
import { ChevronRight, Search } from 'lucide-react'
import Badge from '@/components/Badge'
import Modal from '@/components/Modal'
import TextInput from '@/components/TextInput'
import { useInfiniteScroll } from '@/hooks/useInfiniteScroll'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { canRunRunbooks } from '@/utils/connectionPolicy'
import classes from '../Runbooks.module.css'

export default function RolePicker({ opened, onClose, selectedName, onSelect }) {
  const roles = usePaginatedConnections({ pageSize: 50 })
  const iconFor = useConnectionIconGetter()
  const { ensureLoaded, reset } = roles

  useEffect(() => {
    if (opened) ensureLoaded()
    else reset()
  }, [opened, ensureLoaded, reset])

  const valid = useMemo(() => roles.items.filter(canRunRunbooks), [roles.items])
  const sentinel = useInfiniteScroll(roles.loadMore, roles.hasMore && !roles.loading)

  return (
    <Modal opened={opened} onClose={onClose} size={640} title="Select or search a resource role">
      <Stack gap="md">
        <TextInput
          label="Search"
          placeholder="Search resource roles"
          leftSection={<Search size={16} />}
          value={roles.searchValue}
          onChange={(e) => roles.setSearch(e.currentTarget.value)}
          data-autofocus
        />
        <ScrollArea.Autosize mah={360} type="auto">
          <Stack gap={4} role="listbox" aria-label="Resource roles">
            {valid.map((role) => {
              const selected = role.name === selectedName
              return (
                <UnstyledButton
                  key={role.id || role.name}
                  className={classes.pickerRow}
                  data-selected={selected || undefined}
                  role="option"
                  aria-selected={selected}
                  onClick={() => onSelect(role)}
                >
                  <Group gap="sm" wrap="nowrap">
                    <Image src={iconFor(role)} alt="" w={16} h={16} />
                    <Stack gap={0} flex={1} miw={0}>
                      <Text size="sm" truncate>
                        {role.name}
                      </Text>
                      {role.status === 'offline' && (
                        <Text size="xs" c="dimmed">
                          Offline
                        </Text>
                      )}
                    </Stack>
                    {selected && (
                      <Badge color="indigo" variant="light" tt="none">
                        Selected
                      </Badge>
                    )}
                    <ChevronRight size={16} aria-hidden />
                  </Group>
                </UnstyledButton>
              )
            })}
            {!roles.loading && !roles.hasMore && valid.length === 0 && (
              <Text size="sm" c="dimmed" ta="center" py="lg">
                No resource roles found
              </Text>
            )}
            {roles.loading && (
              <Group justify="center" py="sm">
                <Loader size="xs" />
              </Group>
            )}
            <Box ref={sentinel} h={1} />
          </Stack>
        </ScrollArea.Autosize>
      </Stack>
    </Modal>
  )
}
