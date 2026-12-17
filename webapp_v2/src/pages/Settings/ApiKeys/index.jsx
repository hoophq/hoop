import { useState, useEffect } from 'react'
import { useNavigate } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import Button from '@/components/Button'
import { showSnackbar } from '@/utils/snackbar'
import { KeyRound, Unplug } from 'lucide-react'
import PageLoader from '@/components/PageLoader'
import EmptyState from '@/layout/EmptyState'
import SimpleTable from '@/components/SimpleTable'
import ActionMenu from '@/components/ActionMenu'
import Modal from '@/components/Modal'
import Tooltip from '@/components/Tooltip'
import { apiKeysService } from '@/services/apiKeys'
import { truncateKey } from '@/utils/maskedKey'
import { docsUrl } from '@/utils/docsUrl'

function formatDate(dateStr) {
  if (!dateStr) return '—'
  return new Date(dateStr).toLocaleDateString('en-US', {
    year: 'numeric',
    month: 'short',
    day: '2-digit',
  })
}

export default function ApiKeys() {
  const navigate = useNavigate()
  const [keys, setKeys] = useState([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState(null)
  const [confirmRevoke, setConfirmRevoke] = useState(null)

  const showLoader = loading

  async function fetchKeys() {
    try {
      const res = await apiKeysService.list()
      setKeys(res.data ?? [])
    } catch {
      setError('Failed to load API keys.')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    fetchKeys()
  }, [])

  async function handleRevoke(key) {
    try {
      await apiKeysService.revoke(key.id)
      showSnackbar({ level: 'success', text: 'API key deactivated.' })
      fetchKeys()
    } catch {
      showSnackbar({ level: 'error', text: 'Failed to deactivate key.' })
    } finally {
      setConfirmRevoke(null)
    }
  }

  async function handleActivate(key) {
    try {
      await apiKeysService.reactivate(key.id)
      showSnackbar({ level: 'success', text: 'API key activated.' })
      fetchKeys()
    } catch {
      showSnackbar({ level: 'error', text: 'Failed to activate key.' })
    }
  }

  if (showLoader) return <PageLoader />
  if (error) return <PageLoader error h={300} message="Failed to load API keys." />

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>API Keys</Title>
          <Text c="dimmed" size="md">
            Create and manage the keys that call the Hoop API.
          </Text>
        </Stack>
        {keys.length > 0 && (
          <Button pill onClick={() => navigate('/settings/api-keys/new')}>Create new API key</Button>
        )}
      </Group>

      {keys.length === 0 ? (
        <EmptyState
          title="No API Keys yet"
          description="Create a key to call the Hoop API from scripts and tools."
          action={{ label: 'Create new API key', onClick: () => navigate('/settings/api-keys/new') }}
          docsUrl={docsUrl.setup.apis.apiKeys}
          docsLabel="API Keys documentation"
        />
      ) : (
        <SimpleTable legacyStandalone>
          <SimpleTable.Thead>
            <SimpleTable.Tr>
              <SimpleTable.Th>Key</SimpleTable.Th>
              <SimpleTable.Th>Name</SimpleTable.Th>
              <SimpleTable.Th>Created at</SimpleTable.Th>
              <SimpleTable.Th>Created by</SimpleTable.Th>
              <SimpleTable.Th>Last used at</SimpleTable.Th>
              <SimpleTable.Th w={40} />
            </SimpleTable.Tr>
          </SimpleTable.Thead>
          <SimpleTable.Tbody>
            {keys.map((key) => {
              const isRevoked = key.status === 'revoked'
              return (
                <SimpleTable.Tr key={key.id}>
                  <SimpleTable.Td>
                    {isRevoked ? (
                      <Tooltip label="Deactivated key" position="top">
                        <Group gap="xs" wrap="nowrap">
                          <Unplug size={14} color="var(--mantine-color-dimmed)" />
                          <Text size="sm" c="dimmed" ff="monospace">
                            {truncateKey(key.masked_key)}
                          </Text>
                        </Group>
                      </Tooltip>
                    ) : (
                      <Group gap="xs" wrap="nowrap">
                        <KeyRound size={14} color="var(--mantine-color-dimmed)" />
                        <Text size="sm" ff="monospace">
                          {truncateKey(key.masked_key)}
                        </Text>
                      </Group>
                    )}
                  </SimpleTable.Td>
                  <SimpleTable.Td>{key.name ?? '—'}</SimpleTable.Td>
                  <SimpleTable.Td>{formatDate(key.created_at)}</SimpleTable.Td>
                  <SimpleTable.Td>{key.created_by ?? '—'}</SimpleTable.Td>
                  <SimpleTable.Td>{formatDate(key.last_used_at)}</SimpleTable.Td>
                  <SimpleTable.Td>
                    <ActionMenu>
                      <ActionMenu.Item onClick={() => navigate(`/settings/api-keys/${key.id}/configure`)}>
                        Configure
                      </ActionMenu.Item>
                      {isRevoked ? (
                        <ActionMenu.Item onClick={() => handleActivate(key)}>Activate</ActionMenu.Item>
                      ) : (
                        <ActionMenu.Item danger onClick={() => setConfirmRevoke(key)}>
                          Deactivate
                        </ActionMenu.Item>
                      )}
                    </ActionMenu>
                  </SimpleTable.Td>
                </SimpleTable.Tr>
              )
            })}
          </SimpleTable.Tbody>
        </SimpleTable>
      )}

      <Modal
        opened={Boolean(confirmRevoke)}
        onClose={() => setConfirmRevoke(null)}
        title="Deactivate API key"
      >
        <Stack gap="md">
          <Text size="sm">
            Are you sure you want to deactivate &apos;<strong>{confirmRevoke?.name}</strong>&apos;? You can reactivate it later.
          </Text>
          <Group justify="flex-end" gap="sm">
            <Button variant="subtle" onClick={() => setConfirmRevoke(null)}>
              Cancel
            </Button>
            <Button variant="danger" onClick={() => handleRevoke(confirmRevoke)}>
              Deactivate
            </Button>
          </Group>
        </Stack>
      </Modal>
    </Stack>
  )
}
