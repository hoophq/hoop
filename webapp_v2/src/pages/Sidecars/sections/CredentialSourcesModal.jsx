import { Fragment, useState } from 'react'
import { Divider, Group, ScrollArea, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import Modal from '@/components/Modal'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { showSnackbar } from '@/utils/snackbar'
import { Field } from '../components/ListenerForm'
import { formToSources } from '../credentials'
import { setPath } from '../listeners'
import { CREDENTIAL_SOURCE_FIELDS } from '../schema'
import { saveErrorMessage } from '../useListenerEditor'

// Remounts per opening, so the form starts from the stored block.
function Form({ sidecar, onClose }) {
  const patchSidecar = useSidecarStore((s) => s.patchSidecar)
  const [form, setForm] = useState(() => structuredClone(sidecar.configuration?.credentials ?? {}))
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState(null)

  const setField = (path, value) => {
    setForm((f) => setPath(f, path, value))
    setError(null)
  }

  // No checks here: the API answers 422 with the daemon's own problems.
  const save = async () => {
    setSaving(true)
    const { ok, error: refusal } = await patchSidecar(sidecar.id, { credentials: formToSources(form) })
    setSaving(false)

    if (!ok) {
      setError(saveErrorMessage(refusal))
      return
    }

    showSnackbar({ level: 'success', text: 'Credential sources updated.' })
    onClose()
  }

  return (
    <Stack gap="lg">
      <Text size="sm" c="dimmed">
        {"Set where the sidecar reads the credentials it presents upstream. A listener's pool names one of these sources."}
      </Text>
      <Divider />

      {CREDENTIAL_SOURCE_FIELDS.map((f) => (
        <Fragment key={f.key}>
          <Field field={f} path={f.key} form={form} setField={setField} errors={{}} />
          <Divider />
        </Fragment>
      ))}

      {error && (
        <Text size="sm" c="red">
          {error}
        </Text>
      )}
      <Group justify="flex-end" gap="sm">
        <Button variant="secondary" onClick={onClose} disabled={saving}>
          Cancel
        </Button>
        <Button onClick={save} loading={saving}>
          Save
        </Button>
      </Group>
    </Stack>
  )
}

export default function CredentialSourcesModal({ opened, sidecar, onClose }) {
  return (
    <Modal
      opened={opened}
      onClose={onClose}
      title="Credential sources"
      size={892}
      closeOnClickOutside={false}
      scrollAreaComponent={ScrollArea.Autosize}
    >
      <Form sidecar={sidecar} onClose={onClose} />
    </Modal>
  )
}
