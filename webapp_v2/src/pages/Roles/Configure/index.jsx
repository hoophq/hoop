import { useEffect, useState, useRef } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { Stack, Text, Group } from '@mantine/core'
import { useDisclosure } from '@mantine/hooks'
import { ArrowLeft } from 'lucide-react'
import Modal from '@/components/Modal'
import Button from '@/components/Button'
import FormFooter, { FORM_FOOTER_CLEARANCE } from '@/components/FormFooter'
import Tabs from '@/components/Tabs'
import PageLoader from '@/components/PageLoader'
import { showSnackbar } from '@/utils/snackbar'
import { isSidecarMirror } from '@/utils/connectionPolicy'
import { useConfigureRoleStore } from '@/pages/Roles/Configure/store'
import ConfigureHeader from '@/pages/Roles/Configure/ConfigureHeader'
import CredentialsTab from '@/pages/Roles/Configure/CredentialsTab'
import DetailsTab from '@/pages/Roles/Configure/DetailsTab'
import TerminalAccessTab from '@/pages/Roles/Configure/TerminalAccessTab'
import NativeAccessTab from '@/pages/Roles/Configure/NativeAccessTab'
import TestConnectionModal from '@/components/TestConnectionModal'
import SidecarMirrorView from '@/pages/Roles/Configure/sections/SidecarMirrorView'
import { federationOutcomeSnackbar } from '@/pages/Roles/Configure/utils/federation'
import { savedRoleSnackbar } from '@/pages/Roles/Configure/utils/mcpGateway'

function DeleteConfirmationModal({ opened, onClose, onConfirm, connectionName, deleting }) {
  return (
    <Modal opened={opened} onClose={onClose} title="Delete role?" centered size="sm">
      <Stack>
        <Stack gap={4}>
          <Text size="sm">
            {'This action will instantly remove your access to ' +
              connectionName +
              ' and cannot be undone.'}
          </Text>
          <Text size="sm">Are you sure you want to delete this role?</Text>
        </Stack>
        <Group justify="flex-end" mt="xs">
          <Button variant="subtle" onClick={onClose} disabled={deleting}>
            Cancel
          </Button>
          <Button variant="danger" onClick={onConfirm} loading={deleting}>
            Confirm and delete
          </Button>
        </Group>
      </Stack>
    </Modal>
  )
}

export default function ConfigureRolePage() {
  const navigate = useNavigate()
  const { connectionName } = useParams()

  const {
    connection,
    loading,
    error,
    saving,
    deleting,
    testing,
    testResult,
    testModalOpen,
    testAgentStatus,
    testConnectionStatus,
    testDurationMs,
    hasPendingChanges,
    loadConnection,
    loadAuxiliaryData,
    save,
    deleteConnection,
    runTestConnection,
    closeTestModal,
    reset,
  } = useConfigureRoleStore()

  const [tab, setTab] = useState('details')
  const [opened, { open, close }] = useDisclosure(false)
  const formRef = useRef(null)

  useEffect(() => {
    loadConnection(connectionName)
    loadAuxiliaryData()
    return () => reset()
  }, [connectionName, loadConnection, loadAuxiliaryData, reset])

  // The Google consent callback returns here with ?federation_oauth=success|error.
  const [searchParams, setSearchParams] = useSearchParams()
  const oauthOutcomeShown = useRef(false)
  useEffect(() => {
    const outcome = searchParams.get('federation_oauth')
    if (!outcome || oauthOutcomeShown.current) return
    oauthOutcomeShown.current = true
    showSnackbar(federationOutcomeSnackbar(outcome, searchParams.get('reason')))
    const next = new URLSearchParams(searchParams)
    next.delete('federation_oauth')
    next.delete('reason')
    setSearchParams(next, { replace: true })
  }, [searchParams, setSearchParams])

  const handleSave = async () => {
    if (formRef.current && !formRef.current.checkValidity()) {
      // Move focus to Credentials tab where required inputs live.
      setTab('credentials')
      requestAnimationFrame(() => formRef.current?.reportValidity())
      return
    }
    try {
      const updated = await save()
      showSnackbar(savedRoleSnackbar(updated, connection.name))
      navigate('/resources?tab=roles')
    } catch (err) {
      showSnackbar({
        level: 'error',
        text: err?.response?.data?.message || err?.message || 'Failed to save Resource Role.',
      })
    }
  }

  const handleDelete = async () => {
    try {
      await deleteConnection()
      close()
      showSnackbar({ level: 'success', text: 'Resource Role deleted.' })
      navigate('/resources?tab=roles')
    } catch (err) {
      showSnackbar({
        level: 'error',
        text: err?.response?.data?.message || err?.message || 'Failed to delete Resource Role.',
      })
    }
  }

  if (loading) {
    return <PageLoader h={400} />
  }
  if (error) {
    return <Text c="red">{error}</Text>
  }
  if (!connection) {
    return null
  }
  if (isSidecarMirror(connection)) {
    return <SidecarMirrorView connection={connection} onBack={() => navigate(-1)} />
  }

  // Empty auto-placeholder rows (added by the credentials editors so
  // the section never collapses to nothing) should not trip the
  // "Unsaved changes" hint on a fresh load — the store's method
  // filters those out. Bare `useConfigureRoleStore()` above subscribes
  // to the whole slice, so re-renders happen as state changes.
  const dirty = hasPendingChanges()

  return (
    <>
      <DeleteConfirmationModal
        opened={opened}
        onClose={close}
        onConfirm={handleDelete}
        connectionName={connection.name}
        deleting={deleting}
      />

      <TestConnectionModal
        opened={testModalOpen}
        testing={testing}
        agentStatus={testAgentStatus}
        connectionStatus={testConnectionStatus}
        durationMs={testDurationMs}
        errorMessage={testResult?.message}
        connectionName={connection.name}
        onClose={closeTestModal}
      />

      <form
        ref={formRef}
        onSubmit={(e) => {
          e.preventDefault()
          handleSave()
        }}
      >
        <Stack gap="xl" pb={FORM_FOOTER_CLEARANCE}>
          <ConfigureHeader
            connection={connection}
            testing={testing}
            onTest={runTestConnection}
          />

          <Tabs value={tab} onChange={setTab}>
            <Tabs.List mb="lg">
              <Tabs.Tab value="details">Details</Tabs.Tab>
              <Tabs.Tab value="credentials">Credentials</Tabs.Tab>
              <Tabs.Tab value="terminal">Terminal Access</Tabs.Tab>
              <Tabs.Tab value="native">Native Access</Tabs.Tab>
            </Tabs.List>

            <Tabs.Panel value="details" keepMounted pt="lg">
              <DetailsTab connection={connection} />
            </Tabs.Panel>

            <Tabs.Panel value="credentials" keepMounted pt="lg">
              <CredentialsTab connection={connection} />
            </Tabs.Panel>

            <Tabs.Panel value="terminal" keepMounted pt="lg">
              <TerminalAccessTab connection={connection} />
            </Tabs.Panel>

            <Tabs.Panel value="native" keepMounted pt="lg">
              <NativeAccessTab connection={connection} />
            </Tabs.Panel>
          </Tabs>

          {/* Dirty state is surfaced as a subtle hint so users always know
              whether Save is needed. */}
          <FormFooter
            left={
              <Button variant="secondary" leftSection={<ArrowLeft size={16} />} onClick={() => navigate(-1)}>
                Back
              </Button>
            }
          >
            {dirty && (
              <Text size="sm" c="dimmed">
                Unsaved changes
              </Text>
            )}
            <Button variant="danger-light" loading={deleting} onClick={open}>
              Delete
            </Button>
            <Button loading={saving} onClick={handleSave}>
              Save
            </Button>
          </FormFooter>
        </Stack>
      </form>
    </>
  )
}
