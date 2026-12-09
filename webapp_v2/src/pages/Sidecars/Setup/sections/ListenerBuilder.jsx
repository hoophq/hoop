import { Box, Group, Stack } from '@mantine/core'
import { Info, Plus, Trash2 } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Button from '@/components/Button'
import Select from '@/components/Select'
import TextInput from '@/components/TextInput'
import Tooltip from '@/components/Tooltip'
import { STARTER_PROTOCOLS, newListenerRow, upstreamPlaceholder } from '../starterConfig'

const UPSTREAM_HELP =
  'Where the sidecar reaches your resource: its host and port, such as pg-prod.internal:5432. Clients connect to the sidecar, and the sidecar connects here.'

// The label with an info icon. The icon takes the focus, so a keyboard user
// opens the same tooltip.
const upstreamLabel = (
  <Group component="span" gap={4} wrap="nowrap">
    Upstream
    <Tooltip label={UPSTREAM_HELP} multiline w={280}>
      <Box component="span" tabIndex={0} aria-label={UPSTREAM_HELP} display="inline-flex" c="dimmed">
        <Info size={14} aria-hidden="true" />
      </Box>
    </Tooltip>
  </Group>
)

/**
 * The resources a new sidecar fronts, one row each: a protocol and where the
 * sidecar reaches it. The labels sit on the first row only and head the
 * columns, so the list stays one line per listener.
 */
export default function ListenerBuilder({ rows, onChange }) {
  const update = (id, patch) => onChange(rows.map((r) => (r.id === id ? { ...r, ...patch } : r)))
  const remove = (id) => onChange(rows.filter((r) => r.id !== id))

  return (
    <Stack gap="xs">
      {rows.map((row, i) => (
        <Group key={row.id} gap="xs" wrap="nowrap" align="flex-end">
          <Select
            label={i === 0 ? 'Protocol' : undefined}
            aria-label={i === 0 ? undefined : `Protocol of listener ${i + 1}`}
            data={STARTER_PROTOCOLS}
            value={row.protocol}
            onChange={(v) => v && update(row.id, { protocol: v })}
            allowDeselect={false}
            w={170}
          />
          <TextInput
            label={i === 0 ? upstreamLabel : undefined}
            aria-label={i === 0 ? undefined : `Upstream of listener ${i + 1}`}
            placeholder={upstreamPlaceholder(row.protocol)}
            value={row.upstream}
            onChange={(e) => update(row.id, { upstream: e.currentTarget.value })}
            flex={1}
          />
          {rows.length > 1 && (
            <Tooltip label="Remove listener">
              <ActionIcon
                variant="field"
                aria-label={`Remove listener ${i + 1}`}
                onClick={() => remove(row.id)}
              >
                <Trash2 size={16} aria-hidden="true" />
              </ActionIcon>
            </Tooltip>
          )}
        </Group>
      ))}
      <Button
        variant="subtle"
        size="xs"
        leftSection={<Plus size={14} aria-hidden="true" />}
        onClick={() => onChange([...rows, newListenerRow()])}
        w="fit-content"
      >
        Add listener
      </Button>
    </Stack>
  )
}
