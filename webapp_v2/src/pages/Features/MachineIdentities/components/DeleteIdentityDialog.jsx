import { Text } from '@mantine/core'
import ConfirmDialog from '@/components/ConfirmDialog'

export default function DeleteIdentityDialog({ name, ...props }) {
  return (
    <ConfirmDialog title="Delete Machine Identity" confirmLabel="Delete" danger {...props}>
      <Text size="sm">
        {`Are you sure you want to delete '${name ?? ''}'? This action cannot be undone.`}
      </Text>
    </ConfirmDialog>
  )
}
