import { useEffect, useState } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { Box, Group, Stack, Title } from '@mantine/core'
import { useDisclosure } from '@mantine/hooks'
import { ArrowLeft, Info } from 'lucide-react'
import Alert from '@/components/Alert'
import AttributesSelect from '@/components/AttributesSelect'
import Button from '@/components/Button'
import ConnectionNamesMultiSelect from '@/components/ConnectionNamesMultiSelect'
import PageLoader from '@/components/PageLoader'
import SectionRow from '@/components/SectionRow'
import Textarea from '@/components/Textarea'
import TextInput from '@/components/TextInput'
import DeleteIdentityDialog from '../components/DeleteIdentityDialog'
import { LIST_PATH } from '../helpers'
import { canSave, createIdentityFormStore } from './store'

function IdentityForm({ identityName }) {
  const navigate = useNavigate()
  const isEdit = identityName !== undefined
  const [useForm] = useState(() => createIdentityFormStore(identityName))
  const form = useForm()
  const { load } = form
  const [deleteOpened, deleteDialog] = useDisclosure(false)

  useEffect(() => {
    load()
  }, [load])

  if (form.status === 'loading') return <PageLoader h={300} />
  if (form.status === 'error') {
    return <PageLoader error h={300} message="Failed to load Machine Identity." />
  }

  const handleSubmit = async (event) => {
    event.preventDefault()
    const next = await form.save()
    if (next) navigate(next)
  }

  const handleDelete = async () => {
    const next = await form.remove()
    deleteDialog.close()
    if (next) navigate(next)
  }

  return (
    <>
      <form onSubmit={handleSubmit}>
        <Stack gap="xl">
          <Box>
            <Button
              variant="subtle"
              size="sm"
              type="button"
              leftSection={<ArrowLeft size={16} />}
              onClick={() => navigate(LIST_PATH)}
            >
              Back
            </Button>
          </Box>

          <Group justify="space-between" align="flex-start">
            <Title order={1}>{isEdit ? 'Edit Machine Identity' : 'Create Machine Identity'}</Title>
            <Group gap="sm">
              {isEdit && (
                <Button variant="danger-light" type="button" onClick={deleteDialog.open} disabled={form.submitting}>
                  Delete
                </Button>
              )}
              <Button type="submit" disabled={!canSave(form)} loading={form.submitting}>
                Save
              </Button>
            </Group>
          </Group>

          <Stack gap="xxlAlt">
            <SectionRow
              title="Set Machine Identity information"
              description="Used to identify this Machine Identity across your infrastructure."
            >
              <Stack gap="md">
                <TextInput
                  label="Name"
                  placeholder="e.g. backend-prod"
                  value={form.name}
                  onChange={(event) => form.setName(event.currentTarget.value)}
                  disabled={isEdit}
                  autoFocus={!isEdit}
                  required
                />
                <Textarea
                  label="Description (Optional)"
                  placeholder="Describe the service that uses this identity"
                  value={form.description}
                  onChange={(event) => form.setDescription(event.currentTarget.value)}
                />
              </Stack>
            </SectionRow>

            <SectionRow
              title="Roles configuration"
              description="Select the Resource Roles this identity gets credentials for."
              callout={
                <Alert color="gray" variant="light" icon={<Info size={16} />}>
                  {"Roles requiring approval aren't available."}
                </Alert>
              }
            >
              <ConnectionNamesMultiSelect
                value={form.connectionNames}
                onChange={form.setConnectionNames}
                required
              />
            </SectionRow>

            <SectionRow
              title="Attributes configuration"
              description="This identity also gets credentials for each Resource Role with one of these Attributes."
            >
              <AttributesSelect
                label="Attributes"
                placeholder="Select or type to create"
                options={form.attributeOptions.map((name) => ({ value: name, label: name }))}
                value={form.attributes}
                onChange={form.setAttributes}
                onCreate={form.createAttribute}
              />
            </SectionRow>
          </Stack>
        </Stack>
      </form>

      <DeleteIdentityDialog
        name={identityName}
        opened={deleteOpened}
        loading={form.submitting}
        onConfirm={handleDelete}
        onClose={deleteDialog.close}
      />
    </>
  )
}

export default function MachineIdentityForm() {
  const { name } = useParams()
  return <IdentityForm key={name ?? ''} identityName={name} />
}
