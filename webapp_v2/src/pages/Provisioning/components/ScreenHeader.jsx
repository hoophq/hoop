import { Group, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft } from 'lucide-react'
import Button from '@/components/Button'

export default function ScreenHeader({ title, badge, description, disabled, onBack }) {
  return (
    <Stack gap="sm" align="flex-start">
      <Button variant="subtle" size="sm" leftSection={<ArrowLeft size={16} />} disabled={disabled} onClick={onBack}>
        Back to Provisioning Hub
      </Button>
      <Group gap="sm">
        <Title order={1}>{title}</Title>
        {badge}
      </Group>
      <Text size="md" c="dimmed">
        {description}
      </Text>
    </Stack>
  )
}
