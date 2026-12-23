import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { Box, Group, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft, ListVideo, Rotate3d, Search } from 'lucide-react'
import Button from '@/components/Button'
import ConfirmDialog from '@/components/ConfirmDialog'
import PageLoader from '@/components/PageLoader'
import Table from '@/components/Table'
import TextInput from '@/components/TextInput'
import ValueFilter from '@/components/ValueFilter'
import EmptyState from '@/layout/EmptyState'
import { LIST_PATH, editPath, filterCredentials, uniqueSorted } from '../helpers'
import CredentialRow from './CredentialRow'
import { createIdentityRolesStore } from './store'

const COLUMNS = [
  { key: 'toggle', label: 'Credentials', width: 'max-content', labelHidden: true, control: 'toggle' },
  { key: 'name', label: 'Resource Role' },
  { key: 'actions', label: 'Actions', width: 'max-content', align: 'end', labelHidden: true },
]

function IdentityRoles({ identityName }) {
  const navigate = useNavigate()
  const [useRoles] = useState(() => createIdentityRolesStore(identityName))
  const { status, description, credentials, roleAttributes, rotating, load, rotate } = useRoles()

  const [search, setSearch] = useState('')
  const [role, setRole] = useState(null)
  const [attribute, setAttribute] = useState(null)
  const [toRotate, setToRotate] = useState(null)

  useEffect(() => {
    load()
  }, [load])

  const names = useMemo(() => uniqueSorted(credentials.map((c) => c.connection_name)), [credentials])
  const attributes = useMemo(
    () => uniqueSorted(names.flatMap((name) => roleAttributes.get(name) ?? [])),
    [names, roleAttributes],
  )
  const visible = filterCredentials(credentials, { search, role, attribute, roleAttributes })

  if (status === 'loading') return <PageLoader h={300} />
  if (status === 'error') {
    return <PageLoader error h={300} message="Failed to load credentials." />
  }

  const handleRotate = async () => {
    await rotate(toRotate)
    setToRotate(null)
  }

  return (
    <Stack gap="xl">
      <Box>
        <Button
          variant="subtle"
          size="sm"
          leftSection={<ArrowLeft size={16} />}
          onClick={() => navigate(LIST_PATH)}
        >
          Back
        </Button>
      </Box>

      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>{identityName}</Title>
          {description && (
            <Text size="md" c="dimmed">
              {description}
            </Text>
          )}
        </Stack>
        <Button onClick={() => navigate(editPath(identityName))}>Configure</Button>
      </Group>

      <Stack gap="md">
        <Title order={2}>Roles</Title>

        {credentials.length === 0 ? (
          <EmptyState
            compact
            title="No credentials yet"
            description="Configure this Machine Identity and add a Resource Role."
          />
        ) : (
          <>
            <Group gap="sm">
              <TextInput
                aria-label="Search by Resource Role"
                placeholder="Search by Resource Role"
                value={search}
                onChange={(event) => setSearch(event.currentTarget.value)}
                leftSection={<Search size={16} />}
                w={280}
              />
              <ValueFilter
                icon={Rotate3d}
                label="Resource Role"
                values={names}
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
                title="No Resource Roles match your filters"
                description="Try changing the search or clearing a filter above."
              />
            ) : (
              <Table columns={COLUMNS} header={false} aria-label="Credentials by Resource Role">
                {visible.map((credential) => (
                  <CredentialRow
                    key={credential.connection_name}
                    credential={credential}
                    onRotate={() => setToRotate(credential.connection_name)}
                  />
                ))}
              </Table>
            )}
          </>
        )}
      </Stack>

      <ConfirmDialog
        opened={toRotate !== null}
        title="Rotate credentials"
        confirmLabel="Rotate credentials"
        danger
        loading={rotating}
        onConfirm={handleRotate}
        onClose={() => setToRotate(null)}
      >
        <Text size="sm">
          {`Rotating the credentials for "${toRotate ?? ''}" will revoke the current ones immediately. Any machine, job or service still using them will lose access and may crash. Are you sure you want to continue?`}
        </Text>
      </ConfirmDialog>
    </Stack>
  )
}

export default function MachineIdentityRoles() {
  const { name } = useParams()
  return <IdentityRoles key={name} identityName={name} />
}
