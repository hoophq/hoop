import { useNavigate } from 'react-router-dom'
import { Box, Flex, Group, Stack, Text, Title } from '@mantine/core'
import { FileCode, TriangleAlert } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import List from '@/components/List'
import Callout from '@/pages/Sidecars/components/Callout'

// The sidecar read failed: the config-file rules are unknown, not absent.
export function FileAnalyzerRulesError({ onRetry }) {
  return (
    <Callout
      icon={TriangleAlert}
      tone="warning"
      action={
        <Button variant="light" size="xs" flex="0 0 auto" onClick={onRetry}>
          Try again
        </Button>
      }
    >
      <Text size="sm">Could not load the rules that sidecars set in their config file.</Text>
    </Callout>
  )
}

// DES-259: the rules sidecars set in their own config file, read-only. They
// look like the Hoop rules list; the action opens the sidecar, whose page
// reads the reported file.
export default function FileAnalyzerRules({ rules }) {
  const navigate = useNavigate()
  if (rules.length === 0) return null

  return (
    <Stack gap="md">
      <Stack gap={4}>
        <Title order={2} size="h4">
          From sidecar config files
        </Title>
        <Text size="sm" c="dimmed">
          {"These rules are set in each sidecar's config file. Edit them in that file."}
        </Text>
      </Stack>
      <List>
        {rules.map((rule) => (
          <Box key={rule.key}>
            <Flex p="lg" align="center" justify="space-between" gap="md">
              <Stack gap="xs" flex={1} miw={0}>
                <Group gap="sm">
                  <Text fw={500} fz="lg">
                    {rule.listenerName}
                  </Text>
                  <Badge tag chip variant="light" color="gray" icon={<FileCode size={12} aria-hidden="true" />}>
                    Config file
                  </Badge>
                </Group>
                <Text size="sm" c="dimmed">
                  {`${rule.sidecarName} · ${rule.summary}`}
                </Text>
              </Stack>
              <Button
                variant="default"
                onClick={() =>
                  navigate(`/sidecars/${rule.sidecarId}`)
                }
              >
                View sidecar
              </Button>
            </Flex>
          </Box>
        ))}
      </List>
    </Stack>
  )
}
