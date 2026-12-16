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
import { aiAgentsService } from '@/services/aiAgents'
import { truncateKey } from '@/utils/maskedKey'
import { docsUrl } from '@/utils/docsUrl'

const LIST_PATH = '/ai-agents-identities'
const NEW_PATH = '/ai-agents-identities/new'

function formatDate(dateStr) {
  if (!dateStr) return '—'
  return new Date(dateStr).toLocaleDateString('en-US', {
    year: 'numeric',
    month: 'short',
    day: '2-digit',
  })
}

export default function AiAgentsIdentities() {
  const navigate = useNavigate()
  const [agents, setAgents] = useState([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState(null)
  const [confirmRevoke, setConfirmRevoke] = useState(null)

  const showLoader = loading

  async function fetchAgents() {
    try {
      const res = await aiAgentsService.list()
      setAgents(res.data ?? [])
    } catch {
      setError('Failed to load AI agents.')
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    fetchAgents()
  }, [])

  async function handleRevoke(agent) {
    try {
      await aiAgentsService.revoke(agent.id)
      showSnackbar({ level: 'success', text: 'AI Agent deactivated.' })
      fetchAgents()
    } catch {
      showSnackbar({ level: 'error', text: 'Failed to deactivate AI Agent.' })
    } finally {
      setConfirmRevoke(null)
    }
  }

  async function handleReactivate(agent) {
    try {
      await aiAgentsService.reactivate(agent.id)
      showSnackbar({ level: 'success', text: 'AI Agent reactivated.' })
      fetchAgents()
    } catch {
      showSnackbar({ level: 'error', text: 'Failed to reactivate AI Agent.' })
    }
  }

  if (showLoader) return <PageLoader />
  if (error) return <PageLoader error h={300} message="Failed to load AI Agents Identities." />

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>AI Agents Identities</Title>
          <Text c="dimmed" size="md">
            Create scoped, auditable identities for your AI agents.
          </Text>
        </Stack>
        {agents.length > 0 && (
          <Button pill onClick={() => navigate(NEW_PATH)}>Create new AI Agent</Button>
        )}
      </Group>

      {agents.length === 0 ? (
        <EmptyState
          title="No AI Agent Identities yet"
          description="Create one to give your AI tools scoped, auditable access to Hoop."
          action={{ label: 'Create new AI Agent', onClick: () => navigate(NEW_PATH) }}
          docsUrl={docsUrl.features.mcpServer}
          docsLabel="AI Agent Identities documentation"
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
            {agents.map((agent) => {
              const isRevoked = agent.status === 'revoked'
              return (
                <SimpleTable.Tr key={agent.id}>
                  <SimpleTable.Td>
                    {isRevoked ? (
                      <Tooltip label="Deactivated key" position="top">
                        <Group gap="xs" wrap="nowrap">
                          <Unplug size={14} color="var(--mantine-color-dimmed)" />
                          <Text size="sm" c="dimmed" ff="monospace">
                            {truncateKey(agent.masked_key)}
                          </Text>
                        </Group>
                      </Tooltip>
                    ) : (
                      <Group gap="xs" wrap="nowrap">
                        <KeyRound size={14} color="var(--mantine-color-dimmed)" />
                        <Text size="sm" ff="monospace">
                          {truncateKey(agent.masked_key)}
                        </Text>
                      </Group>
                    )}
                  </SimpleTable.Td>
                  <SimpleTable.Td>{agent.name ?? '—'}</SimpleTable.Td>
                  <SimpleTable.Td>{formatDate(agent.created_at)}</SimpleTable.Td>
                  <SimpleTable.Td>{agent.created_by ?? '—'}</SimpleTable.Td>
                  <SimpleTable.Td>{formatDate(agent.last_used_at)}</SimpleTable.Td>
                  <SimpleTable.Td>
                    <ActionMenu>
                      <ActionMenu.Item onClick={() => navigate(`${LIST_PATH}/${agent.id}/configure`)}>
                        Configure
                      </ActionMenu.Item>
                      {isRevoked ? (
                        <ActionMenu.Item onClick={() => handleReactivate(agent)}>
                          Reactivate AI Agent
                        </ActionMenu.Item>
                      ) : (
                        <ActionMenu.Item danger onClick={() => setConfirmRevoke(agent)}>
                          Deactivate AI Agent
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
        title="Deactivate AI Agent"
      >
        <Stack gap="md">
          <Text size="sm">
            {`Are you sure you want to deactivate '${confirmRevoke?.name ?? ''}'? You can reactivate it later.`}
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
