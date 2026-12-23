import { List, Text } from '@mantine/core'
import Alert from '@/components/Alert'
import { plural } from '../resources'

const SHOWN = 10

// `results`: what the store's queue resolved to, [{ item: { name }, ok, error }].
export default function Failures({ results }) {
  const failed = results.filter((r) => !r.ok)
  if (!failed.length) return null
  return (
    <Alert color="red" title={`Failed to save ${plural(failed.length, 'Resource')}.`}>
      <List size="sm">
        {failed.slice(0, SHOWN).map(({ item, error }) => (
          <List.Item key={item.name}>{`${item.name}: ${error}`}</List.Item>
        ))}
      </List>
      {failed.length > SHOWN && <Text size="sm">{`${failed.length - SHOWN} more failed.`}</Text>}
    </Alert>
  )
}
