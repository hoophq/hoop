import { Group, Text } from '@mantine/core'
import Button from '@/components/Button'
import List from '@/components/List'
import RuleTrafficBadge from '@/components/RuleTrafficBadge'

// One row of the guardrails list: a List.Row, so List draws the border, the
// corners and the line between rows.
export default function GuardrailListItem({ guardrail, traffic, onConfigure }) {
  return (
    <List.Row>
      <List.Cell>
        <Group gap="xs">
          <Text fw={600} truncate>
            {guardrail.name}
          </Text>
          {traffic && <RuleTrafficBadge traffic={traffic} />}
        </Group>
        {guardrail.description && (
          <Text size="xs" c="dimmed" lineClamp={2}>
            {guardrail.description}
          </Text>
        )}
      </List.Cell>
      {/* Hoop-managed guardrails (protection profiles) are immutable — the
          API rejects updates, so there is nothing to configure. */}
      {!guardrail.managed_by && (
        <List.Cell>
          <Button variant="secondary" size="sm" onClick={() => onConfigure(guardrail.id)}>
            Configure
          </Button>
        </List.Cell>
      )}
    </List.Row>
  )
}
