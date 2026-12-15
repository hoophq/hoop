import { Group, Text } from '@mantine/core'
import Button from '@/components/Button'
import List from '@/components/List'
import RuleTrafficBadge from '@/components/RuleTrafficBadge'

// One row of the rules list: a List.Row, so List draws the border, the
// corners and the line between rows.
export default function RuleListItem({ rule, traffic, onConfigure }) {
  return (
    <List.Row>
      <List.Cell>
        <Group gap="xs">
          <Text fw={600} truncate>
            {rule.name || 'Unnamed Rule'}
          </Text>
          {traffic && <RuleTrafficBadge traffic={traffic} />}
        </Group>
        {/* A managed rule has no Configure action, so its full description
            shows here. */}
        {rule.description && (
          <Text size="xs" c="dimmed" lineClamp={rule.managed_by ? undefined : 2}>
            {rule.description}
          </Text>
        )}
      </List.Cell>
      {/* Hoop-managed rules (protection profiles) are immutable — the API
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
