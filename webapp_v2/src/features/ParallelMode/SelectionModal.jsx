import { useEffect, useMemo, useState } from 'react'
import { Box, Group, Image, Loader, ScrollArea, Stack, Text, UnstyledButton, VisuallyHidden } from '@mantine/core'
import { ChevronRight, FastForward, Info, Search } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Checkbox from '@/components/Checkbox'
import Modal from '@/components/Modal'
import TextInput from '@/components/TextInput'
import { useInfiniteScroll } from '@/hooks/useInfiniteScroll'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { MIN_ROLES, SOURCE_BADGE, plural, validForParallel } from './helpers'
import { useParallelModeStore } from './store'
import classes from './ParallelMode.module.css'

function RoleRow({ role, checked, badge, onToggle, iconFor }) {
  return (
    <UnstyledButton
      className={classes.row}
      data-checked={checked || undefined}
      onClick={() => onToggle(role)}
      role="checkbox"
      aria-checked={checked}
      aria-label={`${role.name}${badge ? `, ${badge.toLowerCase()}` : ''}`}
    >
      <Group gap="sm" wrap="nowrap">
        <Image src={iconFor(role)} alt="" w={16} h={16} />
        <Text size="sm" fw={500} flex={1} truncate>
          {role.name}
        </Text>
        {badge && (
          <Badge color="indigo" variant="light" tt="none" aria-hidden>
            {badge}
          </Badge>
        )}
        <Checkbox checked={checked} readOnly tabIndex={-1} aria-hidden />
      </Group>
    </UnstyledButton>
  )
}

function SectionToggle({ label, expanded, onToggle }) {
  return (
    <UnstyledButton className={classes.section} aria-expanded={expanded} onClick={onToggle}>
      <Group gap={4}>
        <ChevronRight size={14} className={classes.chevron} data-expanded={expanded || undefined} aria-hidden />
        <Text size="xs" c="dimmed">
          {label}
        </Text>
      </Group>
    </UnstyledButton>
  )
}

export default function SelectionModal() {
  const modal = useParallelModeStore((s) => s.modal)
  const selected = useParallelModeStore((s) => s.selected)
  const toggle = useParallelModeStore((s) => s.toggle)
  const clearAll = useParallelModeStore((s) => s.clearAll)
  const confirm = useParallelModeStore((s) => s.confirm)
  const cancel = useParallelModeStore((s) => s.cancel)
  const roles = usePaginatedConnections({ pageSize: 50 })
  const iconFor = useConnectionIconGetter()
  const [expanded, setExpanded] = useState({ selected: true, all: true })
  const { reset, ensureLoaded } = roles

  useEffect(() => {
    if (modal.opened) ensureLoaded()
    else reset()
  }, [modal.opened, ensureLoaded, reset])

  const selectedNames = useMemo(() => new Set(selected.map((r) => r.name)), [selected])
  const valid = useMemo(
    () => roles.items.filter((r) => validForParallel(r, modal.source)),
    [roles.items, modal.source],
  )
  const rows = valid.filter((r) => !selectedNames.has(r.name))
  const sentinel = useInfiniteScroll(roles.loadMore, roles.hasMore && !roles.loading)
  const twoSections = selected.length > 0
  const allOpen = !twoSections || expanded.all
  const badgeFor = (role) => (role.name === modal.hostName ? SOURCE_BADGE[modal.source] : null)
  const count = selected.length

  let empty = null
  if (!rows.length && !roles.loading && !roles.hasMore) {
    if (valid.length) empty = 'Every resource role here is already selected'
    else if (roles.searchValue.trim()) empty = `No resource role matches "${roles.searchValue.trim()}"`
    else empty = 'No resource roles found'
  }

  return (
    <Modal
      opened={modal.opened}
      onClose={cancel}
      size={640}
      title={
        <Group gap="xs" role="status" aria-label={`${plural(count, 'resource role')} selected for parallel execution`}>
          <FastForward size={16} aria-hidden />
          <span>Parallel Mode</span>
          <Badge color="green" variant="filled" aria-hidden>
            {count}
          </Badge>
        </Group>
      }
    >
      <Stack gap="md">
        <TextInput
          label="Search"
          placeholder="Search resource roles"
          leftSection={<Search size={16} />}
          value={roles.searchValue}
          onChange={(e) => roles.setSearch(e.currentTarget.value)}
          data-autofocus
        />
        <ScrollArea.Autosize mah={320} type="auto">
          <Stack gap={4}>
            {twoSections && (
              <SectionToggle
                label={`Selected (${count})`}
                expanded={expanded.selected}
                onToggle={() => setExpanded((e) => ({ ...e, selected: !e.selected }))}
              />
            )}
            {twoSections &&
              expanded.selected &&
              selected.map((role) => (
                <RoleRow key={`s-${role.name}`} role={role} checked badge={badgeFor(role)} onToggle={toggle} iconFor={iconFor} />
              ))}
            {twoSections && (
              <SectionToggle
                label="All resource roles"
                expanded={allOpen}
                onToggle={() => setExpanded((e) => ({ ...e, all: !e.all }))}
              />
            )}
            {allOpen &&
              rows.map((role) => (
                <RoleRow key={role.name} role={role} checked={false} badge={badgeFor(role)} onToggle={toggle} iconFor={iconFor} />
              ))}
            {allOpen && empty && (
              <Text size="sm" c="dimmed" ta="center" py="lg" role="status">
                {empty}
              </Text>
            )}
            {allOpen && roles.loading && (
              <Group justify="center" py="sm">
                <Loader size="xs" />
              </Group>
            )}
            {allOpen && <Box ref={sentinel} h={1} />}
          </Stack>
        </ScrollArea.Autosize>
        <VisuallyHidden role="status" aria-live="polite" aria-atomic="true">
          {`${plural(count, 'resource role')} selected`}
        </VisuallyHidden>
        <Group justify="space-between">
          {count < MIN_ROLES ? (
            <Group gap="xs">
              <Info size={16} aria-hidden />
              <Text size="sm" c="dimmed">
                Select at least two resource roles
              </Text>
            </Group>
          ) : (
            <Button variant="danger-light" size="sm" onClick={clearAll}>
              Unselect all
            </Button>
          )}
          <Group gap="sm">
            <Button variant="subtle" size="sm" onClick={cancel}>
              Cancel
            </Button>
            <Button size="sm" disabled={count < MIN_ROLES} onClick={confirm}>
              Next
            </Button>
          </Group>
        </Group>
      </Stack>
    </Modal>
  )
}
