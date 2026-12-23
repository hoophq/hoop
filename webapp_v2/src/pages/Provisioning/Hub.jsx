import { useMemo, useState } from 'react'
import { Group, SimpleGrid, Stack, Text, Title } from '@mantine/core'
import { CircleAlert, Search } from 'lucide-react'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import Pagination from '@/components/Pagination'
import Tabs from '@/components/Tabs'
import TextInput from '@/components/TextInput'
import EmptyState from '@/layout/EmptyState'
import { inStage, PAGE_SIZE, plural, STAGE, TABS, visibleResources } from './resources'
import FunnelCard from './sections/FunnelCard'
import ImportModal from './sections/ImportModal'
import JobBanner from './sections/JobBanner'
import ResourcesTable from './sections/ResourcesTable'
import { useProvisioningStore } from './store'

const EMPTY = {
  manage: 'All Resources have an admin account',
  provision: 'No Resources are ready for role provisioning yet',
}

function StageBanner({ stage, resources, selected, onOpen }) {
  const chosen = resources.filter((r) => selected.has(r.id))
  const targets = chosen.length ? chosen : resources
  const target = chosen.length ? `${chosen.length} selected` : plural(resources.length, 'Resource')
  const admin = stage === STAGE.NEEDS_ADMIN
  const one = resources.length === 1
  const screen = admin ? 'admin' : 'roles'
  const reason = admin
    ? `${one ? 'needs' : 'need'} an admin account before Hoop can provision roles.`
    : `${one ? 'has' : 'have'} an admin account but no roles provisioned yet.`

  return (
    <Callout
      icon={CircleAlert}
      tone="warning"
      action={
        <Group gap="xs" wrap="nowrap">
          <Button variant="outline-gray" size="sm" onClick={() => onOpen(screen, resources, 'csv')}>
            Import CSV
          </Button>
          <Button variant="secondary" size="sm" onClick={() => onOpen(screen, targets)}>
            {`${admin ? 'Set up' : 'Provision'} ${target}`}
          </Button>
        </Group>
      }
    >
      <Text size="sm" fw={600}>
        {admin ? 'Admin accounts needed' : 'Role provisioning needed'}
      </Text>
      <Text size="sm">{`${plural(resources.length, 'Resource')} ${reason}`}</Text>
    </Callout>
  )
}

function BulkActions({ resources, onOpen, onClear }) {
  const byStage = (...stages) => resources.filter((r) => stages.includes(r.stage))
  const actions = [
    ['Set up admin', 'admin', byStage(STAGE.NEEDS_ADMIN)],
    ['Provision roles', 'roles', byStage(STAGE.NEEDS_ROLES)],
    ['Edit admin', 'admin', byStage(STAGE.NEEDS_ROLES, STAGE.READY)],
    ['Edit roles', 'roles', byStage(STAGE.READY)],
    ['Edit inventory', 'inventory', resources],
  ].filter(([, , targets]) => targets.length > 0)

  return (
    <Group gap="sm" role="group" aria-label="Actions on the selected Resources">
      <Text size="sm" fw={600}>{`${resources.length} selected`}</Text>
      {actions.map(([label, screen, targets]) => (
        <Button key={label} variant="secondary" size="sm" onClick={() => onOpen(screen, targets)}>
          {`${label} (${targets.length})`}
        </Button>
      ))}
      <Button variant="subtle" size="sm" onClick={onClear}>
        Clear selection
      </Button>
    </Group>
  )
}

export default function Hub({ filters, onFilters, onTab, selected, onSelected, onOpen, onOpenJob }) {
  const resources = useProvisioningStore((s) => s.resources)
  const error = useProvisioningStore((s) => s.error)
  const [importing, setImporting] = useState(false)

  const { tab, search } = filters
  const { stage } = TABS.find((t) => t.value === tab)
  const total = resources.length
  const count = (s) => inStage(resources, s).length
  const inTab = inStage(resources, stage)
  const visible = useMemo(() => visibleResources(resources, { stage, search }), [resources, stage, search])
  const chosen = resources.filter((r) => selected.has(r.id))
  const pages = Math.max(1, Math.ceil(visible.length / PAGE_SIZE))
  const page = Math.min(filters.page, pages)
  const rows = visible.slice((page - 1) * PAGE_SIZE, page * PAGE_SIZE)

  let body
  if (visible.length > 0) {
    body = <ResourcesTable rows={rows} visible={visible} selected={selected} onSelected={onSelected} onOpen={onOpen} />
  } else if (inTab.length > 0) {
    body = (
      <EmptyState
        compact
        title={`No Resources match "${search}"`}
        action={
          <Button variant="secondary" onClick={() => onFilters({ search: '', page: 1 })}>
            Clear search
          </Button>
        }
      />
    )
  } else if (total > 0) {
    body = <EmptyState compact title={EMPTY[tab]} />
  } else {
    body = (
      <EmptyState
        title="No Resources yet"
        description="Import a CSV file to add your databases to the catalog."
        action={{ label: 'Import Resources', onClick: () => setImporting(true) }}
      />
    )
  }

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Provisioning Hub</Title>
          <Text size="md" c="dimmed">
            Track and provision every database Resource connected to Hoop.
          </Text>
          {total > 0 && (
            <Text size="sm" c="dimmed">{`${plural(total, 'Resource')} · ${count(STAGE.READY)} complete`}</Text>
          )}
        </Stack>
        {total > 0 && (
          <Button pill onClick={() => setImporting(true)}>
            Import Resources
          </Button>
        )}
      </Group>

      {error && (
        <Alert color="red" title="Failed to refresh Resources.">
          {error}
        </Alert>
      )}

      <JobBanner onView={onOpenJob} />

      {total > 0 && (
        <SimpleGrid cols={{ base: 1, sm: 3 }}>
          <FunnelCard title="Inventory" text={plural(total, 'Resource')} value={total} total={total} />
          <FunnelCard
            title="Manage"
            text={`${count(STAGE.NEEDS_ADMIN)} pending`}
            value={count(STAGE.NEEDS_ADMIN)}
            total={total}
            pending
          />
          <FunnelCard
            title="Provision"
            text={`${count(STAGE.NEEDS_ROLES)} pending`}
            value={count(STAGE.NEEDS_ROLES)}
            total={total}
            pending
          />
        </SimpleGrid>
      )}

      {total === 0 ? (
        body
      ) : (
        <Tabs value={tab} onChange={onTab}>
          <Tabs.List aria-label="Provisioning stages">
            {TABS.map((t) => (
              <Tabs.Tab key={t.value} value={t.value}>{`${t.label} (${count(t.stage)})`}</Tabs.Tab>
            ))}
          </Tabs.List>
          <Tabs.Panel value={tab} pt="lg">
            <Stack gap="md">
              {stage && inTab.length > 0 && (
                <StageBanner stage={stage} resources={inTab} selected={selected} onOpen={onOpen} />
              )}
              <TextInput
                label="Search by name"
                placeholder="pg-prod"
                leftSection={<Search size={16} />}
                value={search}
                onChange={(e) => onFilters({ search: e.currentTarget.value, page: 1 })}
                maw={400}
              />
              {chosen.length > 0 && (
                <BulkActions resources={chosen} onOpen={onOpen} onClear={() => onSelected(new Set())} />
              )}
              {body}
              {visible.length > 0 && (
                <Group justify="space-between">
                  <Text size="sm" c="dimmed">
                    {`${plural(visible.length, 'Resource')} · ${chosen.length} selected`}
                  </Text>
                  {pages > 1 && <Pagination total={pages} value={page} onChange={(p) => onFilters({ page: p })} />}
                </Group>
              )}
            </Stack>
          </Tabs.Panel>
        </Tabs>
      )}

      {importing && <ImportModal onClose={() => setImporting(false)} />}
    </Stack>
  )
}
