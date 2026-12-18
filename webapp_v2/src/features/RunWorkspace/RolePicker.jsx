import { useEffect, useMemo } from 'react'
import { Box, Group, Image, Loader, ScrollArea, Stack, Text, VisuallyHidden } from '@mantine/core'
import { Search } from 'lucide-react'
import Badge from '@/components/Badge'
import Modal from '@/components/Modal'
import Table from '@/components/Table'
import TextInput from '@/components/TextInput'
import { useInfiniteScroll } from '@/hooks/useInfiniteScroll'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { useConnectionIconGetter } from '@/utils/connectionIcons'

const COLUMNS = [
  { key: 'name', label: 'Resource Role', width: 'minmax(0, 1fr)' },
  { key: 'state', label: 'State', width: 'max-content', align: 'end', labelHidden: true },
]

export default function RolePicker({ opened, onClose, selectedName, onSelect, isValid }) {
  const roles = usePaginatedConnections({ pageSize: 50 })
  const iconFor = useConnectionIconGetter()
  const { ensureLoaded, reset } = roles

  useEffect(() => {
    if (opened) ensureLoaded()
    else reset()
  }, [opened, ensureLoaded, reset])

  const valid = useMemo(() => roles.items.filter(isValid), [roles.items, isValid])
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
        <VisuallyHidden role="status" aria-live="polite" aria-atomic="true">
          {valid.length > 0 ? `${valid.length} resource role${valid.length === 1 ? '' : 's'} found` : ''}
        </VisuallyHidden>
        <ScrollArea.Autosize mah={360} type="auto">
          {valid.length > 0 && (
            <Table columns={COLUMNS} header={false} aria-label="Resource roles">
              {valid.map((role) => {
                const selected = role.name === selectedName
                return (
                  <Table.Row key={role.id || role.name} selected={selected} onClick={() => onSelect(role)}>
                    <Table.Cell column="name">
                      <Group gap="sm" wrap="nowrap">
                        <Image src={iconFor(role)} w={20} h={20} fit="contain" alt="" />
                        <Stack gap={0} miw={0}>
                          <Text fw={600} truncate>
                            {role.name}
                          </Text>
                          {role.status === 'offline' && (
                            <Text size="xs" c="dimmed">
                              Offline
                            </Text>
                          )}
                        </Stack>
                      </Group>
                    </Table.Cell>
                    <Table.Cell column="state">
                      {selected && (
                        <Badge color="indigo" variant="light" tt="none">
                          Selected
                        </Badge>
                      )}
                    </Table.Cell>
                  </Table.Row>
                )
              })}
            </Table>
          )}
          {!roles.loading && !roles.hasMore && valid.length === 0 && (
            <Text size="sm" c="dimmed" ta="center" py="lg" role="status">
              No resource roles found
            </Text>
          )}
          {roles.loading && (
            <Group justify="center" py="sm">
              <Loader size="xs" />
            </Group>
          )}
          <Box ref={sentinel} h={1} />
        </ScrollArea.Autosize>
      </Stack>
    </Modal>
  )
}
