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

const SAVED_HINT = 'A value is saved. Leave empty to keep it.'

export default function RepositoryFields({ row, index, count, onChange, onRemove }) {
  const isPrivate = row.repositoryType === 'private'
  const isHttp = isPrivate && row.credentialType === 'http'
  const isSsh = isPrivate && row.credentialType === 'ssh'
  const field = (name) => (event) => onChange({ [name]: event.currentTarget.value })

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
            <Radio value="public" label="Public" />
            <Radio value="private" label="Private" />
          </Group>
        </Radio.Group>

        {isPrivate && (
          <Radio.Group
            label="Credential type"
            value={row.credentialType}
            onChange={(value) => onChange({ credentialType: value })}
          >
            <Group gap="lg" mt="xs">
              <Radio value="http" label="HTTP" />
              <Radio value="ssh" label="SSH" />
            </Group>
          </Radio.Group>
        )}

        <TextInput
          label="Git URL"
          placeholder="https://github.com/your-org/runbooks"
          required
          value={row.gitUrl}
          onChange={field('gitUrl')}
        />

        {isHttp && (
          <>
            <TextInput
              label="User (Optional)"
              description="Defaults to oauth2. Set it only for a Git provider that needs a specific user."
              autoComplete="off"
              value={row.httpUser}
              onChange={field('httpUser')}
            />
            <PasswordInput
              label="Access password or token"
              description={row.saved.gitPassword ? SAVED_HINT : undefined}
              autoComplete="new-password"
              value={row.httpToken}
              onChange={field('httpToken')}
            />
          </>
        )}

        {isSsh && (
          <>
            <Textarea
              label="SSH key"
              description={row.saved.sshKey ? SAVED_HINT : undefined}
              placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
              minRows={6}
              maxRows={12}
              autoComplete="off"
              spellCheck={false}
              value={row.sshKey}
              onChange={field('sshKey')}
            />
            <TextInput
              label="SSH user (Optional)"
              autoComplete="off"
              value={row.sshUser}
              onChange={field('sshUser')}
            />
            <PasswordInput
              label="SSH key password (Optional)"
              description={row.saved.sshKeyPassword ? SAVED_HINT : undefined}
              autoComplete="new-password"
              value={row.sshKeyPassword}
              onChange={field('sshKeyPassword')}
            />
            <Textarea
              label="SSH known hosts file (Optional)"
              placeholder="hostname[,ip] key-type public-key [comment]"
              minRows={4}
              spellCheck={false}
              value={row.sshKnownHosts}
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
            >
              Remove repository
            </Button>
          </Group>
        )}
      </Stack>
    </SectionRow>
  )
}
