import { useCallback, useEffect, useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import { ListVideo, Rotate3d } from 'lucide-react'
import ActionMenu from '@/components/ActionMenu'
import Button from '@/components/Button'
import List from '@/components/List'
import PageLoader from '@/components/PageLoader'
import ValueFilter from '@/components/ValueFilter'
import EmptyState from '@/layout/EmptyState'
import { machineIdentitiesService } from '@/services/machineIdentities'
import { showSnackbar } from '@/utils/snackbar'
import DeleteIdentityDialog from './components/DeleteIdentityDialog'
import { NEW_PATH, editPath, filterIdentities, rolesPath, uniqueSorted } from './helpers'

export default function MachineIdentities() {
  const navigate = useNavigate()
  const [identities, setIdentities] = useState([])
  const [status, setStatus] = useState('loading')
  const [role, setRole] = useState(null)
  const [attribute, setAttribute] = useState(null)
  const [toDelete, setToDelete] = useState(null)
  const [deleting, setDeleting] = useState(false)

  const fetchIdentities = useCallback(async () => {
    try {
      const { data } = await machineIdentitiesService.list()
      setIdentities(data ?? [])
      setStatus('ready')
    } catch {
      setStatus('error')
    }
  }, [])

  useEffect(() => {
    fetchIdentities()
  }, [fetchIdentities])

  const roles = useMemo(() => uniqueSorted(identities.flatMap((i) => i.connection_names ?? [])), [identities])
  const attributes = useMemo(() => uniqueSorted(identities.flatMap((i) => i.attributes ?? [])), [identities])
  const visible = useMemo(
    () => filterIdentities(identities, { role, attribute }),
    [identities, role, attribute],
  )

  const handleDelete = async () => {
    setDeleting(true)
    try {
      await machineIdentitiesService.remove(toDelete)
      showSnackbar({ level: 'success', text: `Machine Identity "${toDelete}" deleted.` })
      await fetchIdentities()
    } catch (error) {
      showSnackbar({
        level: 'error',
        text: 'Failed to delete Machine Identity.',
        description: error?.response?.data?.message,
      })
    } finally {
      setDeleting(false)
      setToDelete(null)
    }
  }

  if (status === 'loading') return <PageLoader h={300} />
  if (status === 'error') {
    return <PageLoader error h={300} message="Failed to load Machine Identities." />
  }

  const isEmpty = identities.length === 0
  const goCreate = () => navigate(NEW_PATH)

  return (
    <Stack gap="xl">
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Machine Identities</Title>
          <Text size="md" c="dimmed">
            Create an identity for services or applications to securely access Resources.
          </Text>
        </Stack>
        {!isEmpty && (
          <Button pill onClick={goCreate}>
            Create Machine Identity
          </Button>
        )}
      </Group>

      {isEmpty ? (
        <EmptyState
          title="No Machine Identities yet"
          description="Create a Machine Identity to give a service its own access to Resources."
          action={{ label: 'Create Machine Identity', onClick: goCreate }}
        />
      ) : (
        <>
          <Group gap="sm">
            <ValueFilter
              icon={Rotate3d}
              label="Resource Role"
              values={roles}
              selected={role}
              onSelect={setRole}
              onClear={() => setRole(null)}
            />
            <ValueFilter
              icon={ListVideo}
              label="Attribute"
              values={attributes}
              selected={attribute}
              onSelect={setAttribute}
              onClear={() => setAttribute(null)}
            />
          </Group>

          {visible.length === 0 ? (
            <EmptyState
              compact
              title="No Machine Identities match your filters"
              description="Try clearing a filter above."
            />
          ) : (
            <List>
              {visible.map((identity) => (
                <List.Row key={identity.name}>
                  <List.Cell>
                    <Text fw={600} truncate>
                      {identity.name}
                    </Text>
                    {identity.description && (
                      <Text size="xs" c="dimmed" lineClamp={2}>
                        {identity.description}
                      </Text>
                    )}
                  </List.Cell>
                  <List.Cell>
                    <Group gap="sm" wrap="nowrap">
                      <Button variant="secondary" size="sm" onClick={() => navigate(rolesPath(identity.name))}>
                        View roles
                      </Button>
                      <ActionMenu>
                        <ActionMenu.Item onClick={() => navigate(editPath(identity.name))}>
                          Configure
                        </ActionMenu.Item>
                        <ActionMenu.Item danger onClick={() => setToDelete(identity.name)}>
                          Delete
                        </ActionMenu.Item>
                      </ActionMenu>
                    </Group>
                  </List.Cell>
                </List.Row>
              ))}
            </List>
          )}
        </>
      )}

      <DeleteIdentityDialog
        name={toDelete}
        opened={toDelete !== null}
        loading={deleting}
        onConfirm={handleDelete}
        onClose={() => setToDelete(null)}
      />
    </Stack>
  )
}
