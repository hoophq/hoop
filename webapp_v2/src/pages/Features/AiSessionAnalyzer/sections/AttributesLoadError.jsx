import { Text } from '@mantine/core'
import { TriangleAlert } from 'lucide-react'
import Button from '@/components/Button'
import Callout from '@/components/Callout'

// Without the attributes, the role filter misses the rules that reach a role
// through one.
export default function AttributesLoadError({ onRetry }) {
  return (
    <Callout
      icon={TriangleAlert}
      tone="warning"
      action={
        <Button variant="secondary" size="sm" flex="0 0 auto" onClick={onRetry}>
          Try again
        </Button>
      }
    >
      <Text size="sm">Could not load the attributes. The filters can miss rules that use them.</Text>
    </Callout>
  )
}
