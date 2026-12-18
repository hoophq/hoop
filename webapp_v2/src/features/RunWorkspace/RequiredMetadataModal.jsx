import { useState } from 'react'
import { Group, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import Modal from '@/components/Modal'
import TextInput from '@/components/TextInput'

function Fields({ fields, onSubmit, onCancel }) {
  const [values, setValues] = useState(() => Object.fromEntries(fields.map((f) => [f, ''])))
  const [errors, setErrors] = useState({})

  const submit = (event) => {
    event.preventDefault()
    const missing = Object.fromEntries(fields.filter((f) => !values[f]?.trim()).map((f) => [f, `${f} is required.`]))
    setErrors(missing)
    const first = fields.find((f) => missing[f])
    if (first) {
      document.getElementById(`required-metadata-${first}`)?.focus()
      return
    }
    onSubmit(values)
  }

  return (
    <form onSubmit={submit} noValidate>
      <Stack gap="lg">
        <Text size="sm" c="dimmed">
          Fill out the following information to proceed with your request.
        </Text>
        {fields.map((field) => (
          <TextInput
            key={field}
            id={`required-metadata-${field}`}
            label={field}
            withAsterisk
            value={values[field]}
            error={errors[field]}
            onChange={(e) => {
              const value = e.currentTarget.value
              setValues((v) => ({ ...v, [field]: value }))
            }}
          />
        ))}
        <Group justify="flex-end" gap="sm">
          <Button variant="subtle" size="sm" onClick={onCancel}>
            Cancel
          </Button>
          <Button size="sm" type="submit">
            Send and Run
          </Button>
        </Group>
      </Stack>
    </form>
  )
}

export default function RequiredMetadataModal({ fields, onSubmit, onCancel }) {
  return (
    <Modal
      opened={Boolean(fields)}
      onClose={onCancel}
      closeOnClickOutside={false}
      title="Required information"
      size={600}
    >
      {fields && <Fields fields={fields} onSubmit={onSubmit} onCancel={onCancel} />}
    </Modal>
  )
}
