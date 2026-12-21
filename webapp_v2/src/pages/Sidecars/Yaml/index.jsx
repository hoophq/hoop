import { useEffect, useState } from 'react'
import { Navigate, useNavigate, useParams } from 'react-router-dom'
import { Group, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft, Download, Info } from 'lucide-react'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import ConfirmDialog from '@/components/ConfirmDialog'
import Modal from '@/components/Modal'
import PageLoader from '@/components/PageLoader'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { useUserStore } from '@/stores/useUserStore'
import { showSnackbar } from '@/utils/snackbar'
import { SidecarStatusBadge } from '../components/SidecarDetails'
import { usesConfigFile } from '../config'
import YamlEditorPanel from '../sections/YamlEditorPanel'
import { YAML_EDITOR_FLAG, useYamlEditor } from '../useYamlEditor'

function Parent({ name, onClick }) {
  return (
    <Button variant="subtle" size="sm" leftSection={<ArrowLeft size={16} />} onClick={onClick} px={0} w="fit-content">
      {`Back to ${name}`}
    </Button>
  )
}

// The download says what the file lacks before it is taken (YED-09): Hoop
// keeps the configuration as data, so the file is written from that data.
function DownloadModal({ opened, onClose, name, text }) {
  const download = () => {
    const url = URL.createObjectURL(new Blob([text], { type: 'application/yaml' }))
    const a = document.createElement('a')
    a.href = url
    a.download = `${name}.yaml`
    a.click()
    URL.revokeObjectURL(url)
    onClose()
  }
  return (
    <Modal opened={opened} onClose={onClose} title="Download YAML" size="lg">
      <Stack gap="lg">
        <Text size="sm">
          Hoop keeps this configuration as data, so the file has no comments and no anchors. A block that repeats is
          written out each time.
        </Text>
        <Group justify="flex-end" gap="sm">
          <Button variant="subtle" onClick={onClose}>
            Cancel
          </Button>
          <Button leftSection={<Download size={16} />} onClick={download}>
            {`Download ${name}.yaml`}
          </Button>
        </Group>
      </Stack>
    </Modal>
  )
}

function Editor({ sidecar, onLeave }) {
  const editor = useYamlEditor(sidecar.id)
  const refreshSidecar = useSidecarStore((s) => s.refreshSidecar)
  const [downloading, setDownloading] = useState(false)
  const [leaving, setLeaving] = useState(false)
  const count = editor.check.problems.length
  const blocked = editor.check.status === 'checking' || (editor.check.status === 'done' && count > 0)

  const leave = () => (editor.dirty ? setLeaving(true) : onLeave())

  const save = async () => {
    const result = await editor.save()
    if (result.ok) {
      // The defaults a new listener got are bindings, read with the sidecar.
      refreshSidecar(sidecar.id).catch(() => {})
      showSnackbar({ level: 'success', text: `Configuration of "${sidecar.name}" saved.` })
    } else if (result.error) {
      showSnackbar({
        level: 'error',
        text: 'Failed to save the configuration.',
        description: result.error.response?.data?.message ?? result.error.message,
      })
    }
  }

  if (editor.load.status === 'loading') return <PageLoader h={300} />
  // A gateway older than the editor has no route for it (YED-12).
  if (editor.load.status === 'missing') {
    return (
      <Stack gap="xl">
        <DownloadModal
          opened={downloading}
          onClose={() => setDownloading(false)}
          name={sidecar.name}
          text={editor.text}
        />
        <Parent name={sidecar.name} onClick={onLeave} />
        <Callout icon={Info} tone="info">
          <Stack gap="sm" align="flex-start">
            <Text size="sm">
              The YAML editor is not on this gateway yet. Edit the configuration with the forms on the sidecar page.
            </Text>
            {/* The routes went away after the admin typed: keep their text. */}
            {editor.dirty && (
              <Button variant="secondary" size="sm" leftSection={<Download size={16} />} onClick={() => setDownloading(true)}>
                Download your text
              </Button>
            )}
          </Stack>
        </Callout>
      </Stack>
    )
  }
  if (editor.load.status === 'error') {
    return <PageLoader error h={300} message="Failed to load the configuration as YAML." />
  }

  return (
    <Stack gap="xl">
      <DownloadModal
        opened={downloading}
        onClose={() => setDownloading(false)}
        name={sidecar.name}
        text={editor.text}
      />
      <ConfirmDialog
        opened={leaving}
        title="Leave without saving?"
        confirmLabel="Leave"
        onConfirm={onLeave}
        onClose={() => setLeaving(false)}
      >
        <Text size="sm">The changes to this configuration are not saved.</Text>
      </ConfirmDialog>

      <Group justify="space-between" align="flex-start" wrap="nowrap">
        <Stack gap="xs">
          <Parent name={sidecar.name} onClick={leave} />
          <Group gap="md" align="center">
            <Title order={1}>Edit as YAML</Title>
            <SidecarStatusBadge sidecar={sidecar} />
          </Group>
          <Text size="md" c="dimmed">
            {`Edit the configuration of ${sidecar.name} as text. The sidecar applies it at its next check-in.`}
          </Text>
        </Stack>
        <Group gap="sm" wrap="nowrap" flex="0 0 auto">
          <Button variant="secondary" leftSection={<Download size={16} />} onClick={() => setDownloading(true)}>
            Download YAML
          </Button>
          <Button onClick={save} loading={editor.saving} disabled={!editor.dirty || blocked}>
            Save and apply
          </Button>
        </Group>
      </Group>

      {editor.conflict && (
        <Callout
          icon={Info}
          tone="warning"
          action={
            <Button variant="secondary" size="sm" onClick={editor.reload} flex="0 0 auto">
              Load the new version
            </Button>
          }
        >
          <Text size="sm">
            Someone changed this configuration after you opened it. Load the new version and apply your change to it.
          </Text>
        </Callout>
      )}

      <YamlEditorPanel sidecar={sidecar} text={editor.text} onChange={editor.setText} check={editor.check} />
    </Stack>
  )
}

/**
 * /sidecars/:id/yaml: the configuration of a sidecar Hoop owns, as YAML. The
 * admin edits the text, sees each problem on its line, and saves it through
 * the checks of the forms. A sidecar its own file runs is not edited here.
 */
export default function SidecarYamlPage() {
  const { id } = useParams()
  const navigate = useNavigate()
  const selected = useSidecarStore((s) => s.selected)
  const selectedId = useSidecarStore((s) => s.selectedId)
  const selectedLoading = useSidecarStore((s) => s.selectedLoading)
  const error = useSidecarStore((s) => s.selectedError)
  const fetchSidecar = useSidecarStore((s) => s.fetchSidecar)
  const clearSelected = useSidecarStore((s) => s.clearSelected)
  const enabled = useUserStore((s) => Boolean(s.featureFlags?.[YAML_EDITOR_FLAG]))

  useEffect(() => {
    fetchSidecar(id)
    return clearSelected
  }, [id, fetchSidecar, clearSelected])

  const back = () => navigate(`/sidecars/${encodeURIComponent(id)}`)

  if (!enabled) return <Navigate to={`/sidecars/${encodeURIComponent(id)}`} replace />
  if (selectedId !== id || selectedLoading) return <PageLoader h={400} />
  if (error) return <PageLoader error h={300} message={error} />
  if (usesConfigFile(selected)) {
    return (
      <Stack gap="xl">
        <Parent name={selected.name} onClick={back} />
        <Callout icon={Info} tone="info">
          <Text size="sm">This sidecar runs its own config file. Edit that file where your team keeps it.</Text>
        </Callout>
      </Stack>
    )
  }
  return <Editor key={selected.id} sidecar={selected} onLeave={back} />
}
