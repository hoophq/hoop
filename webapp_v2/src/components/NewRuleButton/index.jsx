import { Box, Stack, Text } from '@mantine/core'
import { ChevronDown } from 'lucide-react'
import ActionMenu from '@/components/ActionMenu'
import Button from '@/components/Button'
import Tooltip from '@/components/Tooltip'
import { TRAFFIC_AGENT, TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'

const OPTIONS = [
  { traffic: TRAFFIC_AGENT, label: 'For Agent resources', description: 'Resource Roles served by an Agent' },
  { traffic: TRAFFIC_SIDECAR, label: 'For Sidecar listeners', description: 'Listeners of your Sidecars' },
]

// `blocked` maps a traffic to the reason it cannot take a new rule. No
// `traffics` yet means the caller is still counting sidecars.
export default function NewRuleButton({ traffics, onCreate, disabled, blocked = {}, children }) {
  if (traffics.length < 2) {
    const [traffic] = traffics
    const reason = traffic ? blocked[traffic] : undefined
    return (
      <Tooltip label={reason} disabled={!reason}>
        <Box component="span">
          <Button pill onClick={() => onCreate(traffic)} disabled={disabled || !traffic || Boolean(reason)}>
            {children}
          </Button>
        </Box>
      </Tooltip>
    )
  }
  return (
    <ActionMenu
      width={280}
      target={
        <Button pill disabled={disabled} rightSection={<ChevronDown size={16} />}>
          {children}
        </Button>
      }
    >
      {OPTIONS.map(({ traffic, label, description }) => (
        <ActionMenu.Item
          key={traffic}
          disabled={Boolean(blocked[traffic])}
          onClick={() => onCreate(traffic)}
        >
          <Stack gap={2}>
            <Text size="sm">{label}</Text>
            <Text size="xs" c="dimmed">
              {blocked[traffic] || description}
            </Text>
          </Stack>
        </ActionMenu.Item>
      ))}
    </ActionMenu>
  )
}
