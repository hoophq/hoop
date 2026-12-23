import { Group, Text } from '@mantine/core'
import { ListChecks } from 'lucide-react'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import { jobSummary, jobView } from '../planJob'
import { useProvisioningStore } from '../store'

export default function JobBanner({ onView }) {
  const job = useProvisioningStore((s) => s.job)
  const clearJob = useProvisioningStore((s) => s.clearJob)
  const view = jobView(job)
  if (!view.total || view.applied === view.total) return null

  return (
    <Callout
      icon={ListChecks}
      tone={view.failed > 0 && !view.busy ? 'warning' : 'info'}
      action={
        <Group gap="xs" wrap="nowrap">
          <Button variant="secondary" size="sm" onClick={onView}>
            {view.busy ? 'View progress' : 'View results'}
          </Button>
          {!view.busy && (
            <Button variant="subtle" size="sm" onClick={clearJob}>
              Dismiss
            </Button>
          )}
        </Group>
      }
    >
      <Text size="sm" fw={600}>
        Role provisioning
      </Text>
      <Text size="sm">{jobSummary(view)}</Text>
    </Callout>
  )
}
