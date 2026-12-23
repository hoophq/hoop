import { useEffect, useMemo, useState } from 'react'
import { Box, Group, Image, Loader, Text, UnstyledButton, VisuallyHidden } from '@mantine/core'
import { ChevronRight, FastForward, Info, Search } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Checkbox from '@/components/Checkbox'
import {
  SpotlightAction,
  SpotlightActionsList,
  SpotlightEmpty,
  SpotlightFooter,
  SpotlightRoot,
  SpotlightSearch,
  createSpotlight,
} from '@/components/Spotlight'
import { useInfiniteScroll } from '@/hooks/useInfiniteScroll'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { MIN_ROLES, SOURCE_BADGE, filterItems, plural, validForParallel } from './helpers'
import { useParallelModeStore } from './store'
import classes from './ParallelMode.module.css'

// The row is the control: the checkbox only shows its state, as in CLJS.
function RoleRows({ roles, checked, badgeFor, onToggle, iconFor }) {
  return roles.map((role) => {
    const badge = badgeFor(role)
    return (
      <SpotlightAction
        key={role.name}
        label={role.name}
        leftSection={<Image src={iconFor(role)} w={16} h={16} fit="contain" alt="" />}
        rightSection={
          <Group gap="sm" wrap="nowrap">
            {badge && (
              <Badge tag variant="light" color="indigo" aria-hidden>
                {badge}
              </Badge>
            )}
            <Checkbox.Indicator checked={checked} size="sm" aria-hidden />
          </Group>
        }
        aria-label={`${role.name}${badge ? `, ${badge.toLowerCase()}` : ''}, ${checked ? 'checked' : 'not checked'}`}
        closeSpotlightOnTrigger={false}
        onClick={() => onToggle(role)}
      />
    )
  })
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
  const [[store, dialog]] = useState(createSpotlight)
  const roles = usePaginatedConnections({ pageSize: 50 })
  const iconFor = useConnectionIconGetter()
  const [expanded, setExpanded] = useState({ selected: true, all: true })
  const { reset, ensureLoaded } = roles

  useEffect(() => {
    if (modal.opened) {
      ensureLoaded()
      dialog.open()
    } else {
      reset()
      dialog.close()
    }
  }, [modal.opened, ensureLoaded, reset, dialog])

  // Next and Cancel close the modal before the dialog; a close the dialog starts (Escape, outside click) cancels.
  const onDialogClose = () => {
    if (useParallelModeStore.getState().modal.opened) cancel()
  }

  const selectedNames = useMemo(() => new Set(selected.map((r) => r.name)), [selected])
  const valid = useMemo(
    () => roles.items.filter((r) => validForParallel(r, modal.source)),
    [roles.items, modal.source],
  )
  const rows = valid.filter((r) => !selectedNames.has(r.name))
  const sentinel = useInfiniteScroll(roles.loadMore, roles.hasMore && !roles.loading)
  const shownSelected = filterItems(selected, roles.searchValue)
  const twoSections = shownSelected.length > 0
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
    <SpotlightRoot
      store={store}
      shortcut={null}
      query={roles.searchValue}
      onQueryChange={roles.setSearch}
      onSpotlightClose={onDialogClose}
      clearQueryOnClose={false}
      closeOnActionTrigger={false}
      maxHeight={440}
    >
      <SpotlightSearch
        leftSection={<Search size={16} />}
        placeholder="Search resource roles..."
        aria-label="Search resource roles"
        rightSection={
          <Badge
            size="lg"
            pl="smAlt"
            pr="xsAlt"
            tag
            fullLabel
            variant="light"
            color="green"
            leftSection={<FastForward size={16} aria-hidden />}
            rightSection={
              <Badge color="green" variant="filled" px="xsAlt" miw="var(--badge-height)" aria-hidden>
                {count}
              </Badge>
            }
            role="status"
            aria-label={`${plural(count, 'resource role')} selected for parallel execution`}
          >
            Parallel Mode
          </Badge>
        }
        rightSectionWidth={180}
      />
      <SpotlightActionsList aria-label="Resource roles">
        {twoSections && (
          <SectionToggle
            label={`Selected (${shownSelected.length})`}
            expanded={expanded.selected}
            onToggle={() => setExpanded((e) => ({ ...e, selected: !e.selected }))}
          />
        )}
        {twoSections && expanded.selected && (
          <RoleRows roles={shownSelected} checked badgeFor={badgeFor} onToggle={toggle} iconFor={iconFor} />
        )}
        {twoSections && (
          <SectionToggle
            label="All resource roles"
            expanded={allOpen}
            onToggle={() => setExpanded((e) => ({ ...e, all: !e.all }))}
          />
        )}
        {allOpen && (
          <RoleRows roles={rows} checked={false} badgeFor={badgeFor} onToggle={toggle} iconFor={iconFor} />
        )}
        {allOpen && empty && <SpotlightEmpty role="status">{empty}</SpotlightEmpty>}
        {allOpen && roles.loading && (
          <Group justify="center" py="sm">
            <Loader size="xs" />
          </Group>
        )}
        {allOpen && <Box ref={sentinel} h={1} />}
      </SpotlightActionsList>
      <VisuallyHidden role="status" aria-live="polite" aria-atomic="true">
        {`${plural(count, 'resource role')} selected`}
      </VisuallyHidden>
      <SpotlightFooter>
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
      </SpotlightFooter>
    </SpotlightRoot>
  )
}
