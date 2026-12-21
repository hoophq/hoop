import { useState, useEffect } from 'react'
import { Group, Stack, Text, Title } from '@mantine/core'
import Switch from '@/components/Switch'
import PageLoader from '@/components/PageLoader'
import EmptyState from '@/layout/EmptyState'
import SimpleTable from '@/components/SimpleTable'
import Badge from '@/components/Badge'
import { featureFlagsService } from '@/services/featureFlags'
import { showSnackbar } from '@/utils/snackbar'

const STABILITY_COLOR = {
  experimental: 'orange',
  beta: 'gray',
}

export default function SettingsExperimental() {
  const [flags, setFlags] = useState([])
  const [loading, setLoading] = useState(true)
  const [pending, setPending] = useState(new Set())

  const showLoader = loading

  useEffect(() => {
    featureFlagsService
      .list()
      .then((res) => setFlags(res.data ?? []))
      .catch(() => {
        showSnackbar({
          level: 'error',
          text: 'Failed to load feature flags',
        })
      })
      .finally(() => setLoading(false))
  }, [])

  async function handleToggle(flagName, newValue) {
    const previous = flags.find((f) => f.name === flagName)?.enabled

    setPending((prev) => new Set(prev).add(flagName))
    setFlags((prev) =>
      prev.map((f) => (f.name === flagName ? { ...f, enabled: newValue } : f))
    )

    try {
      const res = await featureFlagsService.update(flagName, { enabled: newValue })
      setFlags((prev) =>
        prev.map((f) => (f.name === flagName ? res.data : f))
      )
    } catch {
      setFlags((prev) =>
        prev.map((f) => (f.name === flagName ? { ...f, enabled: previous } : f))
      )
      showSnackbar({
        level: 'error',
        text: `Failed to update flag "${flagName}"`,
      })
    } finally {
      setPending((prev) => {
        const next = new Set(prev)
        next.delete(flagName)
        return next
      })
    }
  }

  if (showLoader) return <PageLoader h={400} />

  return (
    <Stack gap="xl">
      <Stack gap="sm">
        <Title order={1}>Experimental</Title>
        <Text c="dimmed" size="md">
          Enable or disable experimental and beta features for your organization.
        </Text>
      </Stack>

      {flags.length === 0 ? (
        <EmptyState
          title="No feature flags available"
          description="There are no experimental features configured for this environment."
        />
      ) : (
        <SimpleTable legacyStandalone>
          <SimpleTable.Thead>
            <SimpleTable.Tr>
              <SimpleTable.Th w={220}>Flag</SimpleTable.Th>
              <SimpleTable.Th>Description</SimpleTable.Th>
              <SimpleTable.Th w={130}>Stability</SimpleTable.Th>
              <SimpleTable.Th w={180}>Components</SimpleTable.Th>
              <SimpleTable.Th w={110}>Enabled</SimpleTable.Th>
            </SimpleTable.Tr>
          </SimpleTable.Thead>
          <SimpleTable.Tbody>
            {flags.map((flag) => (
              <SimpleTable.Tr key={flag.name}>
                <SimpleTable.Td>
                  <Text size="sm" fw={500}>{flag.name}</Text>
                </SimpleTable.Td>
                <SimpleTable.Td>
                  <Text size="sm" c="dimmed">{flag.description}</Text>
                </SimpleTable.Td>
                <SimpleTable.Td>
                  <Badge
                    variant="light"
                    color={STABILITY_COLOR[flag.stability] ?? 'gray'}
                    fullLabel
                  >
                    {flag.stability}
                  </Badge>
                </SimpleTable.Td>
                <SimpleTable.Td>
                  <Group gap="xs" wrap="wrap">
                    {(flag.components ?? []).map((c) => (
                      <Badge key={c} variant="outline" color="gray" size="xs">
                        {c}
                      </Badge>
                    ))}
                  </Group>
                </SimpleTable.Td>
                <SimpleTable.Td>
                  <Group gap="xs">
                    <Switch
                      checked={flag.enabled ?? false}
                      disabled={pending.has(flag.name)}
                      onChange={(e) => handleToggle(flag.name, e.currentTarget.checked)}
                    />
                    <Text size="sm">{flag.enabled ? 'On' : 'Off'}</Text>
                  </Group>
                </SimpleTable.Td>
              </SimpleTable.Tr>
            ))}
          </SimpleTable.Tbody>
        </SimpleTable>
      )}
    </Stack>
  )
}
