import { Group, Stack } from '@mantine/core'
import { Trash2 } from 'lucide-react'
import Button from '@/components/Button'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'
import PasswordInput from '@/components/PasswordInput'
import Radio from '@/components/Radio'
import SectionRow from '@/components/SectionRow'
import Textarea from '@/components/Textarea'
import TextInput from '@/components/TextInput'
import { docsUrl } from '@/utils/docsUrl'
import { keepsSavedSecrets } from '../helpers'

const SAVED_HINT = 'A value is saved. Leave empty to keep it.'
const URL_CHANGED_HINT = 'The Git URL changed. Enter the value again.'

export default function RepositoryFields({ row, index, count, disabled, onChange, onRemove }) {
  const isPrivate = row.repositoryType === 'private'
  const isHttp = isPrivate && row.credentialType === 'http'
  const isSsh = isPrivate && row.credentialType === 'ssh'
  const field = (name) => (event) => onChange({ [name]: event.currentTarget.value })
  const savedHint = (value) => {
    if (!value) return undefined
    return keepsSavedSecrets(row) ? SAVED_HINT : URL_CHANGED_HINT
  }

  return (
    <SectionRow
      title={count > 1 ? `Git repository ${index + 1}` : 'Git repository'}
      description="Select the repository type and give Hoop access to it."
      callout={
        index === 0 && (
          <DocsBtnCallOut text="Runbooks documentation" href={docsUrl.features.runbooks} />
        )
      }
    >
      <Stack gap="md" maw={600}>
        <Radio.Group
          label="Repository privacy type"
          value={row.repositoryType}
          onChange={(value) => onChange({ repositoryType: value })}
        >
          <Group gap="lg" mt="xs">
            <Radio value="public" label="Public" disabled={disabled} />
            <Radio value="private" label="Private" disabled={disabled} />
          </Group>
        </Radio.Group>

        {isPrivate && (
          <Radio.Group
            label="Credential type"
            value={row.credentialType}
            onChange={(value) => onChange({ credentialType: value })}
          >
            <Group gap="lg" mt="xs">
              <Radio value="http" label="HTTP" disabled={disabled} />
              <Radio value="ssh" label="SSH" disabled={disabled} />
            </Group>
          </Radio.Group>
        )}

        <TextInput
          label="Git URL"
          placeholder="https://github.com/your-org/runbooks"
          required
          value={row.gitUrl}
          disabled={disabled}
          onChange={field('gitUrl')}
        />

        {isHttp && (
          <>
            <TextInput
              label="User (Optional)"
              description="Defaults to oauth2. Set it only for a Git provider that needs a specific user."
              autoComplete="off"
              value={row.httpUser}
              disabled={disabled}
              onChange={field('httpUser')}
            />
            <PasswordInput
              label="Access password or token"
              description={savedHint(row.saved.gitPassword)}
              autoComplete="new-password"
              value={row.httpToken}
              disabled={disabled}
              onChange={field('httpToken')}
            />
          </>
        )}

        {isSsh && (
          <>
            <Textarea
              label="SSH key"
              description={savedHint(row.saved.sshKey)}
              placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
              minRows={6}
              maxRows={12}
              autoComplete="off"
              spellCheck={false}
              value={row.sshKey}
              disabled={disabled}
              onChange={field('sshKey')}
            />
            <TextInput
              label="SSH user (Optional)"
              autoComplete="off"
              value={row.sshUser}
              disabled={disabled}
              onChange={field('sshUser')}
            />
            <PasswordInput
              label="SSH key password (Optional)"
              description={row.sshKey ? undefined : savedHint(row.saved.sshKeyPassword)}
              autoComplete="new-password"
              value={row.sshKeyPassword}
              disabled={disabled}
              onChange={field('sshKeyPassword')}
            />
            <Textarea
              label="SSH known hosts file (Optional)"
              placeholder="hostname[,ip] key-type public-key [comment]"
              minRows={4}
              spellCheck={false}
              value={row.sshKnownHosts}
              disabled={disabled}
              onChange={field('sshKnownHosts')}
            />
          </>
        )}

        {onRemove && (
          <Group justify="flex-end">
            <Button
              variant="danger-light"
              size="sm"
              leftSection={<Trash2 size={14} />}
              onClick={onRemove}
              disabled={disabled}
            >
              Remove repository
            </Button>
          </Group>
        )}
      </Stack>
    </SectionRow>
  )
}
