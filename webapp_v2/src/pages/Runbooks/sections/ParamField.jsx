import { FileInput } from '@mantine/core'
import { Upload } from 'lucide-react'
import Select from '@/components/Select'
import Textarea from '@/components/Textarea'
import TextInput from '@/components/TextInput'
import { isRequired } from '../helpers'

const BLOCKED_NUMBER_KEYS = new Set(['e', 'E', '.', ','])

// A file goes to the gateway as base64, without the data URL prefix.
function readBase64(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result).split(',', 2)[1] || '')
    reader.onerror = () => reject(reader.error)
    reader.readAsDataURL(file)
  })
}

export default function ParamField({ name, meta, value, error, onChange, file, onFileChange }) {
  const common = {
    id: `param-${name}`,
    label: name,
    description: meta?.description || undefined,
    withAsterisk: isRequired(meta),
    error,
  }
  const placeholder = meta?.placeholder || `Define a value for ${name}`
  const lengths = {
    minLength: Number.parseInt(meta?.minlength, 10) || undefined,
    maxLength: Number.parseInt(meta?.maxlength, 10) || undefined,
  }

  switch (meta?.type) {
    case 'select':
      return (
        <Select
          {...common}
          data={(meta.options || []).map(String)}
          value={value || null}
          onChange={(v) => onChange(v ?? '')}
          allowDeselect={!isRequired(meta)}
          searchable
        />
      )
    case 'textarea':
      return (
        <Textarea
          {...common}
          {...lengths}
          placeholder={placeholder}
          value={value}
          onChange={(e) => onChange(e.currentTarget.value)}
        />
      )
    case 'file':
      return (
        <FileInput
          {...common}
          placeholder="Choose a file"
          leftSection={<Upload size={16} />}
          value={file || null}
          clearable
          onChange={async (picked) => {
            onFileChange(picked)
            onChange(picked ? await readBase64(picked) : '')
          }}
        />
      )
    case 'number':
      return (
        <TextInput
          {...common}
          type="number"
          placeholder={placeholder}
          value={value}
          onKeyDown={(e) => BLOCKED_NUMBER_KEYS.has(e.key) && e.preventDefault()}
          onChange={(e) => onChange(e.currentTarget.value)}
        />
      )
    default:
      return (
        <TextInput
          {...common}
          {...lengths}
          type={meta?.type || 'text'}
          placeholder={placeholder}
          value={value}
          onChange={(e) => onChange(e.currentTarget.value)}
        />
      )
  }
}
