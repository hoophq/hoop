import { useEffect, useState } from 'react'
import { Group, Stack, Text } from '@mantine/core'
import AttributesSelect from '@/components/AttributesSelect'
import Button from '@/components/Button'
import Modal from '@/components/Modal'
import { isProfileAttribute, labelForManagedAttribute } from '@/features/ProtectionProfiles/constants'
import { attributesService } from '@/services/attributes'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { showSnackbar } from '@/utils/snackbar'

// Mounted on open, so the field starts from the attributes on screen.
function Form({ sidecar, onClose }) {
  const saveAttributes = useSidecarStore((s) => s.saveAttributes)
  const [value, setValue] = useState(() => sidecar.attributes ?? [])
  const [catalog, setCatalog] = useState([])
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    let live = true
    attributesService
      .listAll()
      .then((rows) => live && setCatalog(rows))
      .catch(() => live && setCatalog([]))
    return () => {
      live = false
    }
  }, [])

  const known = new Set(catalog.map((a) => a.name))
  const options = [
    ...catalog.map((a) => ({
      value: a.name,
      label: a.managed_by ? labelForManagedAttribute(a.name) : a.name,
      managed: Boolean(a.managed_by),
    })),
    // A name typed here, or one the list has not loaded yet.
    ...value
      .filter((name) => !known.has(name))
      .map((name) => ({ value: name, label: labelForManagedAttribute(name), managed: isProfileAttribute(name) })),
  ]
  const managedSelected = options.some((o) => o.managed && value.includes(o.value))

  const save = async () => {
    setSaving(true)
    const { ok, error } = await saveAttributes(sidecar.id, value)
    setSaving(false)
    if (!ok) {
      showSnackbar({
        level: 'error',
        text: 'Failed to save attributes.',
        description: error?.response?.data?.message ?? error?.message,
      })
      return
    }
    showSnackbar({ level: 'success', text: `Attributes of "${sidecar.name}" saved.` })
    onClose()
  }

  return (
    <Stack gap="lg">
      <Stack gap="xs">
        <AttributesSelect
          label="Attributes"
          placeholder="Select or type to create"
          options={options}
          value={value}
          onChange={setValue}
          onCreate={(name) => setValue((current) => [...current, name])}
        />
        <Text size="sm" c="dimmed">
          Every Guardrail, Data Masking and AI Session Analyzer rule tagged with one of these attributes runs on
          this Sidecar&apos;s listeners, where the Sidecar can run it.
        </Text>
        {managedSelected && (
          <Text size="xs" c="dimmed">
            The award pill is your Compliance Pack. Remove it to keep this Sidecar out of the pack.
          </Text>
        )}
      </Stack>
      <Group justify="flex-end" gap="sm">
        <Button variant="subtle" onClick={onClose} disabled={saving}>
          Cancel
        </Button>
        <Button onClick={save} loading={saving}>
          Save
        </Button>
      </Group>
    </Stack>
  )
}

export default function AttributesModal({ opened, sidecar, onClose }) {
  return (
    <Modal opened={opened} onClose={onClose} title="Edit attributes" closeOnClickOutside={false}>
      <Form sidecar={sidecar} onClose={onClose} />
    </Modal>
  )
}
