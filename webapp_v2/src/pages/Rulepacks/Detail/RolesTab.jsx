import { useEffect, useMemo, useState } from 'react'
import { Box, Card, Group, Stack, Text } from '@mantine/core'
import Checkbox from '@/components/Checkbox'
import { ListVideo, Rotate3d, Search, Shapes } from 'lucide-react'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import SimpleTable from '@/components/SimpleTable'
import TextInput from '@/components/TextInput'
import ValueFilter from '@/components/ValueFilter'
import { showSnackbar } from '@/utils/snackbar'
import { useRulepackStore } from '../store'

function connectionTagValues(connection) {
  const tags = connection?.connection_tags
  if (!tags) return []
  return Object.values(tags).filter((v) => typeof v === 'string' && v.trim() !== '')
}

function distinctNonBlank(items, extract) {
  const seen = new Set()
  for (const item of items) {
    const value = extract(item)
    const values = Array.isArray(value) ? value : value == null ? [] : [value]
    for (const v of values) {
      if (v == null) continue
      const str = String(v).trim()
      if (str) seen.add(str)
    }
  }
  return Array.from(seen).sort()
}

function connectionMatchesFilters(connection, filters) {
  const { resource, type, attribute, tag } = filters
  if (resource && connection.resource_name !== resource) return false
  const connType = connection.subtype || connection.type
  if (type && connType !== type) return false
  if (attribute) {
    const attrs = connection.attributes ?? []
    if (!attrs.includes(attribute)) return false
  }
  if (tag) {
    if (!connectionTagValues(connection).includes(tag)) return false
  }
  return true
}

const INITIAL_FILTERS = { resource: null, type: null, attribute: null }

export default function RolesTab() {
  const {
    connections,
    connectionsStatus,
    selectedConnections,
    applying,
    fetchConnections,
    toggleConnection,
    resetSelectedConnections,
    applyConnections,
    hasPendingChanges,
  } = useRulepackStore()

  const [search, setSearch] = useState('')
  const [filters, setFilters] = useState(INITIAL_FILTERS)

  useEffect(() => {
    fetchConnections()
  }, [fetchConnections])

  const loading = connectionsStatus === 'loading'

  const resourceOptions = useMemo(
    () => distinctNonBlank(connections, (c) => c.resource_name),
    [connections],
  )
  const typeOptions = useMemo(
    () => distinctNonBlank(connections, (c) => c.subtype || c.type),
    [connections],
  )
  const attributeOptions = useMemo(
    () => distinctNonBlank(connections, (c) => c.attributes ?? []),
    [connections],
  )

  const anyFilter =
    search.trim().length > 0 || Object.values(filters).some((v) => v != null)

  const visible = useMemo(() => {
    const q = search.trim().toLowerCase()
    return connections
      .filter((c) => connectionMatchesFilters(c, filters))
      .filter((c) => !q || (c.name ?? '').toLowerCase().includes(q))
  }, [connections, filters, search])

  const pending = hasPendingChanges()

  const handleApply = async () => {
    const result = await applyConnections()
    if (result.ok) {
      showSnackbar({
        level: 'success',
        text: 'Rulepack applied.',
      })
      return
    }
    const missing = result.missing
    showSnackbar({
      level: 'error',
      text:
        missing && missing.length > 0
          ? `Unknown Resource Roles: ${missing.join(', ')}`
          : 'Failed to apply rulepack.',
    })
  }

  const setFilter = (key) => (value) =>
    setFilters((current) => ({ ...current, [key]: value }))

  return (
    <Stack gap="md">
      <Group gap="xs" align="flex-start" wrap="wrap">
        <Box flex={1} miw={240}>
          <TextInput
            placeholder="Search roles"
            value={search}
            onChange={(event) => setSearch(event.currentTarget.value)}
            leftSection={<Search size={16} />}
          />
        </Box>
        <ValueFilter
          icon={Rotate3d}
          label="Resource"
          values={resourceOptions}
          selected={filters.resource}
          onSelect={setFilter('resource')}
          onClear={() => setFilter('resource')(null)}
        />
        <ValueFilter
          icon={Shapes}
          label="Type"
          values={typeOptions}
          selected={filters.type}
          onSelect={setFilter('type')}
          onClear={() => setFilter('type')(null)}
        />
        <ValueFilter
          icon={ListVideo}
          label="Attribute"
          values={attributeOptions}
          selected={filters.attribute}
          onSelect={setFilter('attribute')}
          onClear={() => setFilter('attribute')(null)}
        />
      </Group>

      <Card padding={0} withBorder>
        {loading ? (
          <PageLoader h={240} />
        ) : visible.length === 0 ? (
          <Box p="xl" ta="center">
            <Text size="sm" c="dimmed">
              {anyFilter
                ? 'No Resource Roles match your filters.'
                : 'No Resource Roles available.'}
            </Text>
          </Box>
        ) : (
          <SimpleTable legacyStandalone>
            <SimpleTable.Thead>
              <SimpleTable.Tr>
                <SimpleTable.Th>Role name</SimpleTable.Th>
                <SimpleTable.Th>Type</SimpleTable.Th>
                <SimpleTable.Th>Resource</SimpleTable.Th>
              </SimpleTable.Tr>
            </SimpleTable.Thead>
            <SimpleTable.Tbody>
              {visible.map((connection) => (
                <SimpleTable.Tr key={connection.id ?? connection.name}>
                  <SimpleTable.Td>
                    <Group gap="xs" align="center">
                      <Checkbox
                        checked={selectedConnections.has(connection.name)}
                        onChange={() => toggleConnection(connection.name)}
                      />
                      <Text size="sm">{connection.name}</Text>
                    </Group>
                  </SimpleTable.Td>
                  <SimpleTable.Td>
                    <Text size="sm">
                      {connection.subtype || connection.type || ''}
                    </Text>
                  </SimpleTable.Td>
                  <SimpleTable.Td>
                    <Text size="sm">{connection.resource_name || ''}</Text>
                  </SimpleTable.Td>
                </SimpleTable.Tr>
              ))}
            </SimpleTable.Tbody>
          </SimpleTable>
        )}
      </Card>

      {pending && (
        <Group justify="flex-end" gap="xs">
          <Button
            variant="secondary"
            disabled={applying}
            onClick={resetSelectedConnections}
          >
            Discard
          </Button>
          <Button disabled={applying} loading={applying} onClick={handleApply}>
            {applying ? 'Applying...' : 'Apply changes'}
          </Button>
        </Group>
      )}
    </Stack>
  )
}
