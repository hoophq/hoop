import { Fragment, useState } from 'react'
import { Divider, Grid, Group, Stack } from '@mantine/core'
import { Plus } from 'lucide-react'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import { showSnackbar } from '@/utils/snackbar'
import {
  configurationToForm,
  emptyRepository,
  formToConfigurationPayload,
  needsSecretAgain,
  rowsAfterSave,
} from './helpers'
import { useRunbooksSetupStore } from './store'
import RepositoryFields from './sections/RepositoryFields'

function ConfigurationForm({ configuration }) {
  const submitting = useRunbooksSetupStore((s) => s.submitting)
  const saveConfiguration = useRunbooksSetupStore((s) => s.saveConfiguration)
  const [rows, setRows] = useState(() => configurationToForm(configuration))

  const updateRow = (key, patch) =>
    setRows((current) => current.map((row) => (row.key === key ? { ...row, ...patch } : row)))
  const removeRow = (key) => setRows((current) => current.filter((row) => row.key !== key))
  const addRow = () => setRows((current) => [...current, emptyRepository()])

  const handleSubmit = async (event) => {
    event.preventDefault()
    if (rows.some((row) => !row.gitUrl.trim())) {
      showSnackbar({ level: 'error', text: 'Fill in the Git URL of every repository.' })
      return
    }
    if (rows.some(needsSecretAgain)) {
      showSnackbar({
        level: 'error',
        text: 'Enter the token or SSH key again for each repository whose Git URL changed.',
      })
      return
    }
    // The fields stay disabled until the answer: it replaces the rows.
    const result = await saveConfiguration(formToConfigurationPayload(rows))
    if (result.ok) {
      showSnackbar({ level: 'success', text: 'Git repositories saved.' })
      setRows(rowsAfterSave(rows))
      return
    }
    showSnackbar({
      level: 'error',
      text: 'Failed to save Git repositories.',
      description: result.error?.response?.data?.message || result.error?.message,
    })
  }

  return (
    <form onSubmit={handleSubmit}>
      <Stack gap="xxlAlt" pb="xl">
        {rows.map((row, index) => (
          <Fragment key={row.key}>
            {index > 0 && <Divider />}
            <RepositoryFields
              row={row}
              index={index}
              count={rows.length}
              disabled={submitting}
              onChange={(patch) => updateRow(row.key, patch)}
              onRemove={rows.length > 1 ? () => removeRow(row.key) : undefined}
            />
          </Fragment>
        ))}

        <Grid columns={7} gutter="xl">
          <Grid.Col span={{ base: 7, sm: 5 }} offset={{ base: 0, sm: 2 }}>
            <Group justify="space-between" maw={600}>
              <Button
                variant="secondary"
                leftSection={<Plus size={16} />}
                onClick={addRow}
                disabled={submitting}
              >
                Add repository
              </Button>
              <Button type="submit" loading={submitting}>
                Save
              </Button>
            </Group>
          </Grid.Col>
        </Grid>
      </Stack>
    </form>
  )
}

export default function ConfigurationsTab() {
  const configuration = useRunbooksSetupStore((s) => s.configuration)
  const configurationStatus = useRunbooksSetupStore((s) => s.configurationStatus)

  if (configurationStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load the Git repositories." />
  }
  if (configurationStatus === 'idle' || configurationStatus === 'loading') {
    return <PageLoader h={300} />
  }

  return <ConfigurationForm configuration={configuration} />
}
