import { Group, Stack, Text } from '@mantine/core'
import { RotateCw, ShieldAlert } from 'lucide-react'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import CopyButton from '@/components/CopyButton'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'
import PasswordInput from '@/components/PasswordInput'
import SectionRow from '@/components/SectionRow'
import TextInput from '@/components/TextInput'
import { docsUrl } from '@/utils/docsUrl'
import { useAuthConfigStore } from './store'

export default function AdvancedTab() {
  const form = useAuthConfigStore((s) => s.form)
  const generating = useAuthConfigStore((s) => s.generating)
  const saving = useAuthConfigStore((s) => s.saving)
  const setField = useAuthConfigStore((s) => s.setField)
  const generateApiKey = useAuthConfigStore((s) => s.generateApiKey)
  const secret = form.apiKey.secret ?? ''

  return (
    <Stack gap="xxlAlt">
      <SectionRow title="Roles" description="The groups that grant admin and auditor access to Hoop.">
        <Stack gap="md">
          <TextInput
            label="Admin role name"
            description="Members of this group can manage all settings and resources."
            placeholder="admin"
            value={form.adminRole ?? 'admin'}
            onChange={(e) => setField('adminRole', e.currentTarget.value)}
          />
          <TextInput
            label="Auditor role name"
            description="Auditors can review activity but cannot modify settings."
            placeholder="auditor"
            value={form.auditorRole ?? 'auditor'}
            onChange={(e) => setField('auditorRole', e.currentTarget.value)}
          />
        </Stack>
      </SectionRow>

      <SectionRow
        title="Service API key"
        description="Optional configuration that enables programmatic access with admin privileges."
        callout={<DocsBtnCallOut href={docsUrl.setup.apis.apiKeys} text="Read the API Keys docs" />}
      >
        <Stack gap="md">
          <Callout icon={ShieldAlert} tone="warning">
            <Text size="sm">This key has unrestricted access. Store it securely and rotate it regularly.</Text>
          </Callout>
          <Group gap="xs" align="flex-end" wrap="nowrap">
            <PasswordInput
              flex={1}
              label="Secret key"
              description="Generate a new key, then save to apply it."
              placeholder="No key yet"
              value={secret}
              readOnly
            />
            {secret && <CopyButton value={secret} label="Copy API key" variant="field" />}
          </Group>
          <Group>
            <Button
              variant="secondary"
              leftSection={<RotateCw size={16} aria-hidden="true" />}
              loading={generating}
              disabled={saving}
              onClick={generateApiKey}
            >
              Generate new key
            </Button>
          </Group>
        </Stack>
      </SectionRow>
    </Stack>
  )
}
