import { Group, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import List from '@/components/List'
import RuleTrafficBadge from '@/components/RuleTrafficBadge'

// One row of the rules list: a List.Row, so List draws the border, the
// corners and the line between rows.
export default function RuleListItem({ rule, traffic, onConfigure }) {
  return (
    <List.Row>
      {/* The name and description show in full, at their earlier sizes
          (design call, DES-272). */}
      <List.Cell>
        <Stack gap="xs">
          <Group gap="sm">
            <Text fw={500} fz="lg">
              {rule.name || 'Unnamed Rule'}
            </Text>
            {traffic && <RuleTrafficBadge traffic={traffic} />}
          </Group>
          {rule.description && (
            <Text size="sm" c="dimmed">
              {rule.description}
            </Text>
          )}
        </Stack>
      </List.Cell>
      {/* Hoop-managed rules (protection profiles) are immutable: the API
          rejects updates, so there is nothing to configure. */}
      {!rule.managed_by && (
        <List.Cell>
          <Button variant="secondary" size="sm" onClick={() => onConfigure(rule.name)}>
            Configure
          </Button>
        </List.Cell>
      )}
    </List.Row>
  )
}
