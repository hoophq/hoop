import { Box, Stack } from '@mantine/core'
import Badge from '@/components/Badge'

// The vertical line between two SettingsCards of one level, with a "Next"
// pill on it: the card below runs after the one above. 72px wide, so the line
// runs under the 40px card icon (16px header padding + 20px).
const LINE = 10

export default function CardConnector() {
  return (
    <Stack gap={0} align="center" w={72} aria-hidden="true">
      <Box w={1} h={LINE} bg="var(--hoop-border-strong)" />
      <Badge variant="light" color="indigo" tag>
        Next
      </Badge>
      <Box w={1} h={LINE} bg="var(--hoop-border-strong)" />
    </Stack>
  )
}
