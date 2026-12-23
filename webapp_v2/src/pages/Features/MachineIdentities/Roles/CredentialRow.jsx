import { useId, useState } from 'react'
import { Group, Image, SimpleGrid, Text } from '@mantine/core'
import { ChevronDown, ChevronRight } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import ActionMenu from '@/components/ActionMenu'
import Table from '@/components/Table'
import Tabs from '@/components/Tabs'
import Tooltip from '@/components/Tooltip'
import { CredentialField } from '@/features/NativeConnections/components/CredentialField'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { credentialFields } from '../helpers'

export default function CredentialRow({ credential, onRotate }) {
  const [open, setOpen] = useState(false)
  const panelId = useId()
  const getConnectionIcon = useConnectionIconGetter()
  const name = credential.connection_name

  return (
    <>
      <Table.Row>
        <Table.Cell column="toggle">
          <Tooltip label={open ? 'Hide credentials' : 'Show credentials'}>
            <ActionIcon
              variant="subtle"
              aria-label={`${open ? 'Hide' : 'Show'} the credentials of ${name}`}
              aria-expanded={open}
              aria-controls={panelId}
              onClick={() => setOpen((value) => !value)}
            >
              {open ? <ChevronDown size={16} /> : <ChevronRight size={16} />}
            </ActionIcon>
          </Tooltip>
        </Table.Cell>
        <Table.Cell column="name">
          <Group gap="sm" wrap="nowrap">
            <Image
              src={getConnectionIcon({ subtype: credential.connection_subtype })}
              w={20}
              h={20}
              fit="contain"
              alt=""
            />
            <Text fw={600} truncate>
              {name}
            </Text>
          </Group>
        </Table.Cell>
        <Table.Cell column="actions">
          <ActionMenu>
            <ActionMenu.Item danger onClick={onRotate}>
              Rotate credentials
            </ActionMenu.Item>
          </ActionMenu>
        </Table.Cell>
      </Table.Row>

      {/* Clarity records the page; the mask keeps the secrets out of it. */}
      {open && (
        <Table.Panel id={panelId} data-clarity-mask="true">
          <Tabs defaultValue="credentials">
            <Tabs.List>
              <Tabs.Tab value="credentials">Credentials</Tabs.Tab>
              {credential.connection_string && <Tabs.Tab value="connection-uri">Connection URI</Tabs.Tab>}
            </Tabs.List>
            <Tabs.Panel value="credentials" pt="md">
              <SimpleGrid cols={{ base: 1, sm: 2 }}>
                {credentialFields(credential).map(({ label, value }) => (
                  <CredentialField key={label} label={label} value={value} />
                ))}
              </SimpleGrid>
            </Tabs.Panel>
            {credential.connection_string && (
              <Tabs.Panel value="connection-uri" pt="md">
                <CredentialField label="URI" value={credential.connection_string} />
              </Tabs.Panel>
            )}
          </Tabs>
        </Table.Panel>
      )}
    </>
  )
}
