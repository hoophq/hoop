import { useEffect, useRef, useState } from 'react'
import { Flex, Group, Image, Loader, Stack, Text } from '@mantine/core'
import { ChevronDown, ChevronRight } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import List from '@/components/List'
import RuleTrafficBadge from '@/components/RuleTrafficBadge'
import Table from '@/components/Table'
import Tooltip from '@/components/Tooltip'
import { connectionsService } from '@/services/connections'
import { getConnectionIcon } from '@/utils/connectionIcons'
import { ruleEntityBadges } from '../helpers'

function ConnectionsPanel({ id, connections, loading, failed, onRetry, onConfigureConnection }) {
  return (
    <Table.Panel id={id}>
      <Stack gap="sm">
        <Text fw={600}>Resource Roles that use this rule</Text>
        {loading ? (
          <Flex p="md" justify="center">
            <Loader size="sm" />
          </Flex>
        ) : failed ? (
          <Group gap="sm">
            <Text c="dimmed">Could not load the Resource Roles.</Text>
            <Button variant="secondary" size="sm" onClick={onRetry}>
              Retry
            </Button>
          </Group>
        ) : connections.length === 0 ? (
          <Text c="dimmed">No Resource Roles use this rule.</Text>
        ) : (
          <List>
            {connections.map((connection) => (
              <List.Row key={connection.id ?? connection.name}>
                <List.Cell>
                  <Group gap="sm" wrap="nowrap">
                    <Image src={getConnectionIcon(connection)} w={20} h={20} fit="contain" alt="" />
                    <Text truncate>{connection.name}</Text>
                  </Group>
                </List.Cell>
                <List.Cell>
                  <Button variant="secondary" size="sm" onClick={() => onConfigureConnection(connection.name)}>
                    Configure
                  </Button>
                </List.Cell>
              </List.Row>
            ))}
          </List>
        )}
      </Stack>
    </Table.Panel>
  )
}

// One Data Masking rule: a Table.Row of RULE_COLUMNS (DataMasking/index.jsx). The toggle opens a
// panel with the Resource Roles that use the rule, read when it first opens. A failed read is
// not cached: the panel says so and offers Retry.
export default function RuleRow({ rule, traffic, onConfigure, onConfigureConnection }) {
  const [open, setOpen] = useState(false)
  const [connections, setConnections] = useState(null)
  const [failed, setFailed] = useState(false)
  const fetchingRef = useRef(false)
  const badges = ruleEntityBadges(rule)
  const hasConnections = (rule.connection_ids ?? []).length > 0
  const panelId = `masking-rule-panel-${rule.id}`

  useEffect(() => {
    if (!open || connections !== null || failed || fetchingRef.current) return
    fetchingRef.current = true
    connectionsService
      .getConnectionsByIds(rule.connection_ids ?? [])
      .then((rows) => setConnections(rows ?? []))
      .catch(() => setFailed(true))
      .finally(() => {
        fetchingRef.current = false
      })
  }, [open, connections, failed, rule.connection_ids])

  return (
    <>
      <Table.Row>
        <Table.Cell column="toggle">
          {hasConnections && (
            <Tooltip label={open ? 'Hide Resource Roles' : 'Show Resource Roles'}>
              <ActionIcon
                variant="subtle"
                aria-label={`${open ? 'Hide' : 'Show'} the Resource Roles of ${rule.name}`}
                aria-expanded={open}
                aria-controls={panelId}
                onClick={() => setOpen((v) => !v)}
              >
                {open ? <ChevronDown size={16} /> : <ChevronRight size={16} />}
              </ActionIcon>
            </Tooltip>
          )}
        </Table.Cell>
        <Table.Cell column="name">
          <Stack gap={0} miw={0}>
            <Group gap="xs">
              <Text fw={600} truncate>
                {rule.name}
              </Text>
              {traffic && <RuleTrafficBadge traffic={traffic} />}
            </Group>
            {rule.description && (
              <Text size="xs" c="dimmed" lineClamp={2}>
                {rule.description}
              </Text>
            )}
          </Stack>
        </Table.Cell>
        <Table.Cell column="types">
          {badges.length > 0 ? (
            <Group gap="xs" wrap="wrap">
              {badges.map((label, idx) => (
                <Badge key={`${label}-${idx}`} variant="light" color="indigo">
                  {label}
                </Badge>
              ))}
            </Group>
          ) : (
            <Text c="dimmed">None</Text>
          )}
        </Table.Cell>
        <Table.Cell column="actions">
          {/* Hoop-managed rules (protection profiles) are immutable: the API
              rejects updates, so there is nothing to configure. */}
          {!rule.managed_by && (
            <Button variant="secondary" size="sm" onClick={() => onConfigure(rule.id)}>
              Configure
            </Button>
          )}
        </Table.Cell>
      </Table.Row>
      {open && (
        <ConnectionsPanel
          id={panelId}
          connections={connections ?? []}
          loading={connections === null && !failed}
          failed={failed}
          onRetry={() => setFailed(false)}
          onConfigureConnection={onConfigureConnection}
        />
      )}
    </>
  )
}
