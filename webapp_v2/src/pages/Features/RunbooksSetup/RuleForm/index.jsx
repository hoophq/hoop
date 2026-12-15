import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useParams } from 'react-router-dom'
import { Box, Group, Stack, Text, Title } from '@mantine/core'
import { useDisclosure, useInViewport } from '@mantine/hooks'
import { ArrowLeft, TriangleAlert } from 'lucide-react'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import ConfirmDialog from '@/components/ConfirmDialog'
import ConnectionNamesMultiSelect from '@/components/ConnectionNamesMultiSelect'
import MultiSelect from '@/components/MultiSelect'
import PageLoader from '@/components/PageLoader'
import SectionRow from '@/components/SectionRow'
import TextInput from '@/components/TextInput'
import { PAGE_PADDING } from '@/layout/PageLayout'
import { showSnackbar } from '@/utils/snackbar'
import { SETUP_PATH, formToRulePayload, ruleToForm, runbookOptions } from '../helpers'
import { useRunbooksSetupStore } from '../store'
import classes from './RuleForm.module.css'

const serverMessage = (error) => error?.response?.data?.message || error?.message

function RunbooksError({ status, errors }) {
  if (status !== 'error' && errors.length === 0) return null
  const failed = status === 'error'
  const lines = failed ? ['The gateway did not return the Runbooks list.'] : errors
  return (
    <Alert
      color="red"
      variant="light"
      icon={<TriangleAlert size={16} />}
      title={failed ? 'Failed to load Runbooks' : 'Failed to read a Git repository'}
    >
      <Stack gap="xs">
        {lines.map((line) => (
          <Text key={line} size="sm">
            {line}
          </Text>
        ))}
      </Stack>
    </Alert>
  )
}

function RuleFormFields({ rule, id }) {
  const isEdit = Boolean(id)
  const navigate = useNavigate()
  const { ref: sentinelRef, inViewport: headerInView } = useInViewport()
  const [deleteOpened, deleteModal] = useDisclosure(false)

  const groups = useRunbooksSetupStore((s) => s.groups)
  const groupsStatus = useRunbooksSetupStore((s) => s.groupsStatus)
  const repositories = useRunbooksSetupStore((s) => s.runbookRepositories)
  const runbookErrors = useRunbooksSetupStore((s) => s.runbookErrors)
  const runbooksStatus = useRunbooksSetupStore((s) => s.runbooksStatus)
  const submitting = useRunbooksSetupStore((s) => s.submitting)
  const createRule = useRunbooksSetupStore((s) => s.createRule)
  const updateRule = useRunbooksSetupStore((s) => s.updateRule)
  const deleteRule = useRunbooksSetupStore((s) => s.deleteRule)

  const [form, setForm] = useState(() => ruleToForm(rule))
  const setField = (patch) => setForm((current) => ({ ...current, ...patch }))

  // A saved group or Runbook that is gone still shows, so the admin can remove it.
  const groupOptions = useMemo(
    () => [...new Set([...groups, ...(rule?.user_groups ?? [])])],
    [groups, rule],
  )
  const runbookData = useMemo(
    () => runbookOptions(repositories, rule?.runbooks ?? []),
    [repositories, rule],
  )

  // The gateway reads an empty group list as every group: no save without the list.
  const canSubmit = form.name.trim().length > 0 && groupsStatus === 'success' && !submitting
  const loadingGroups = groupsStatus === 'idle' || groupsStatus === 'loading'
  const loadingRunbooks = runbooksStatus === 'idle' || runbooksStatus === 'loading'

  const handleSubmit = async (event) => {
    event.preventDefault()
    if (!canSubmit) return
    const payload = formToRulePayload(form, id)
    const result = isEdit ? await updateRule(id, payload) : await createRule(payload)
    if (result.ok) {
      showSnackbar({
        level: 'success',
        text: `Runbooks rule '${form.name}' ${isEdit ? 'updated' : 'created'}.`,
      })
      navigate(SETUP_PATH)
      return
    }
    showSnackbar({
      level: 'error',
      text: isEdit ? 'Failed to update Runbooks rule.' : 'Failed to create Runbooks rule.',
      description: serverMessage(result.error),
    })
  }

  const handleDelete = async () => {
    const result = await deleteRule(id)
    deleteModal.close()
    if (result.ok) {
      showSnackbar({ level: 'success', text: `Runbooks rule '${rule?.name ?? ''}' deleted.` })
      navigate(SETUP_PATH)
      return
    }
    showSnackbar({
      level: 'error',
      text: 'Failed to delete Runbooks rule.',
      description: serverMessage(result.error),
    })
  }

  return (
    <form onSubmit={handleSubmit}>
      <Stack gap={0}>
        <Box>
          <Button
            variant="subtle"
            leftSection={<ArrowLeft size={16} />}
            onClick={() => navigate(SETUP_PATH)}
            px={0}
            w="fit-content"
            mb="xl"
          >
            Back
          </Button>
        </Box>

        {/* Pulled up by the shell header's height: useInViewport takes no rootMargin. */}
        <Box
          ref={sentinelRef}
          aria-hidden="true"
          pos="relative"
          top="calc(-1 * var(--app-shell-header-offset, 0rem))"
        />
        <Group
          justify="space-between"
          align="center"
          pos="sticky"
          top="var(--app-shell-header-offset, 0rem)"
          bg="var(--mantine-color-body)"
          py="md"
          mb="xl"
          mx={-PAGE_PADDING}
          px={PAGE_PADDING}
          className={classes.stickyHeader}
          data-scrolled={!headerInView || undefined}
        >
          <Title order={2} lts="-0.00625em">
            {isEdit ? 'Edit Runbooks rule' : 'Create a new Runbooks rule'}
          </Title>
          <Group gap="sm">
            {isEdit && (
              <Button variant="danger-light" onClick={deleteModal.open} disabled={submitting}>
                Delete
              </Button>
            )}
            <Button type="submit" disabled={!canSubmit} loading={submitting}>
              Save
            </Button>
          </Group>
        </Group>

        <Stack gap="xxlAlt" pb="xl">
          <SectionRow
            title="Set rule information"
            description="Used to identify the rule in your environment."
          >
            <Stack gap="md" maw={600}>
              <TextInput
                label="Name"
                placeholder="e.g. operations-global"
                required
                autoFocus={!isEdit}
                value={form.name}
                onChange={(e) => setField({ name: e.currentTarget.value })}
              />
              <TextInput
                label="Description (Optional)"
                placeholder="e.g. Runbooks for the operations team"
                value={form.description}
                onChange={(e) => setField({ description: e.currentTarget.value })}
              />
            </Stack>
          </SectionRow>

          <SectionRow
            title="Resource Role configuration"
            description="Select which Resource Roles this rule applies to."
          >
            <Box maw={600}>
              <ConnectionNamesMultiSelect
                value={form.connections}
                onChange={(connections) => setField({ connections })}
              />
            </Box>
          </SectionRow>

          <SectionRow
            title="Group access configuration"
            description="Select which user groups can run the Runbooks of this rule."
          >
            <Box maw={600}>
              <MultiSelect
                label="User Groups"
                placeholder={loadingGroups ? 'Loading user groups...' : 'Select user groups'}
                data={groupOptions}
                value={form.userGroups}
                onChange={(userGroups) => setField({ userGroups })}
                disabled={groupsStatus !== 'success'}
                error={groupsStatus === 'error' ? 'Failed to load user groups. Reload the page.' : undefined}
                searchable
                clearable
                nothingFoundMessage="No user groups found"
              />
            </Box>
          </SectionRow>

          <SectionRow
            title="Available Runbooks"
            description="Select which Runbooks or folders this rule makes available."
          >
            <Stack gap="md" maw={600}>
              <MultiSelect
                label="Runbooks (Optional)"
                placeholder={loadingRunbooks ? 'Loading Runbooks...' : 'Select Runbooks or folders'}
                data={runbookData}
                value={form.runbooks}
                onChange={(runbooks) => setField({ runbooks })}
                disabled={loadingRunbooks}
                searchable
                clearable
                nothingFoundMessage="No Runbooks found"
              />
              <RunbooksError status={runbooksStatus} errors={runbookErrors} />
            </Stack>
          </SectionRow>
        </Stack>

        <ConfirmDialog
          opened={deleteOpened}
          title="Delete Runbooks rule?"
          confirmLabel="Delete"
          danger
          loading={submitting}
          onConfirm={handleDelete}
          onClose={deleteModal.close}
        >
          <Text size="sm">
            {`The rule '${rule?.name ?? ''}' will be deleted. This action cannot be undone.`}
          </Text>
        </ConfirmDialog>
      </Stack>
    </form>
  )
}

export default function RuleForm() {
  const { ruleId } = useParams()
  const isEdit = Boolean(ruleId)

  const active = useRunbooksSetupStore((s) => s.active)
  const activeStatus = useRunbooksSetupStore((s) => s.activeStatus)
  const fetchRule = useRunbooksSetupStore((s) => s.fetchRule)
  const clearActive = useRunbooksSetupStore((s) => s.clearActive)
  const fetchGroups = useRunbooksSetupStore((s) => s.fetchGroups)
  const fetchRunbooks = useRunbooksSetupStore((s) => s.fetchRunbooks)

  useEffect(() => {
    fetchGroups()
    fetchRunbooks()
  }, [fetchGroups, fetchRunbooks])

  useEffect(() => {
    if (isEdit) fetchRule(ruleId)
    return () => clearActive()
  }, [isEdit, ruleId, fetchRule, clearActive])

  if (isEdit && (activeStatus === 'idle' || activeStatus === 'loading')) {
    return <PageLoader h={400} />
  }
  // A blank edit form would overwrite the rule on save.
  if (isEdit && activeStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load Runbooks rule." />
  }

  return (
    <RuleFormFields
      key={isEdit ? (active?.id ?? ruleId) : 'new'}
      rule={isEdit ? active : null}
      id={isEdit ? ruleId : undefined}
    />
  )
}
