import { Text } from '@mantine/core'
import { TriangleAlert } from 'lucide-react'
import Button from '@/components/Button'
import Callout from '@/components/Callout'

// The provider read failed: agent rules wait for it, sidecar rules do not.
export default function ProviderLoadError({ onRetry }) {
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
      <Text size="sm">Could not load the AI provider. Agent rules need it.</Text>
    </Callout>
  )
}
