import { useState } from 'react'
import { Box, Center, Group, ScrollArea, Stack, Text, Title } from '@mantine/core'
import { paramErrors, repoName, sortedParams, initialValues } from '../helpers'
import ParamField from './ParamField'
import workspace from '@/features/RunWorkspace/RunWorkspace.module.css'
import classes from '../Runbooks.module.css'

export const RUNBOOK_FORM_ID = 'runbook-form'

function Breadcrumb({ runbook }) {
  const parts = runbook.name.split('/')
  const file = parts.pop()
  return (
    <Group gap={4} wrap="nowrap" miw={0}>
      <Text size="xs" c="dimmed" truncate>
        {`${repoName(runbook.repository)} / ${parts.length ? `${parts.join(' / ')} / ` : ''}`}
      </Text>
      <Title order={2} size="md" lineClamp={1}>
        {file}
      </Title>
    </Group>
  )
}

export default function RunbookForm({ runbook, onRun }) {
  const metadata = runbook.metadata || {}
  const params = sortedParams(metadata)
  const [values, setValues] = useState(() => initialValues(metadata))
  const [files, setFiles] = useState({})
  const [errors, setErrors] = useState({})

  const submit = (event) => {
    event.preventDefault()
    const found = paramErrors(metadata, values)
    setErrors(found)
    const first = params.find((p) => found[p])
    if (first) {
      document.getElementById(`param-${first}`)?.focus()
      return
    }
    onRun(values)
  }

  const set = (param, value) => {
    setValues((v) => ({ ...v, [param]: value }))
    if (errors[param]) setErrors((e) => ({ ...e, [param]: undefined }))
  }

  return (
    <Box component="form" id={RUNBOOK_FORM_ID} noValidate onSubmit={submit} className={classes.form} h="100%">
      <Group className={workspace.bar} px="sm" wrap="nowrap">
        <Breadcrumb runbook={runbook} />
      </Group>
      <ScrollArea flex={1} type="auto">
        <Stack gap="lg" p="sm" maw={720}>
          <Text size="xs" c="dimmed">
            {params.length ? 'Fill the params below for this Runbook' : 'This runbook has no parameters.'}
          </Text>
          {params.map((param) => (
            <ParamField
              key={param}
              name={param}
              meta={metadata[param]}
              value={values[param] ?? ''}
              error={errors[param]}
              onChange={(value) => set(param, value)}
              file={files[param]}
              onFileChange={(file) => setFiles((f) => ({ ...f, [param]: file }))}
            />
          ))}
          {runbook.error && (
            <Stack gap={4} align="center" ta="center" pt="lg" role="alert">
              <Text fw={700}>Error found.</Text>
              <Text size="sm" className={workspace.preWrap}>
                {runbook.error}
              </Text>
            </Stack>
          )}
        </Stack>
      </ScrollArea>
    </Box>
  )
}

export function NoRunbook() {
  return (
    <Center h="100%" className={classes.form}>
      <Text size="xs" c="dimmed">
        Select an available Runbook on your Library to begin
      </Text>
    </Center>
  )
}
