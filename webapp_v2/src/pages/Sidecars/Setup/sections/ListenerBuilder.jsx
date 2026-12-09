import { Box, Group, Stack, Text } from '@mantine/core'
import { Info, Plus, Trash2 } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Button from '@/components/Button'
import Select from '@/components/Select'
import TextInput from '@/components/TextInput'
import Tooltip from '@/components/Tooltip'
import { STARTER_PROTOCOLS, newListenerRow, starterListeners, upstreamPlaceholder } from '../starterConfig'

const UPSTREAM_HELP =
  'Where the sidecar reaches your resource: its host and port, such as pg-prod.internal:5432. Clients connect to the sidecar, and the sidecar connects here.'

const LISTEN_HELP =
  'Where clients reach the sidecar on this server: host:port, or a port alone for every interface. Leave it empty to use the address shown.'

// A label with an info icon. The icon takes the focus, and the tooltip opens
// on focus and touch too, so a keyboard or touch user reads the same help.
const labelWithInfo = (text, help) => (
  <Group component="span" gap={4} wrap="nowrap">
    {text}
    <Tooltip label={help} multiline w={280} events={{ hover: true, focus: true, touch: true }}>
      <Box component="span" tabIndex={0} aria-label={help} display="inline-flex" c="dimmed">
        <Info size={14} aria-hidden="true" />
      </Box>
    </Tooltip>
  </Group>
)

/**
 * The resources a new sidecar fronts, one row each: a protocol, where the
 * sidecar reaches it, and where clients reach the sidecar. The labels sit on the first row only and head the
 * columns, so the list stays one line per listener.
 */
export default function ListenerBuilder({ rows, onChange }) {
  const update = (id, patch) => onChange(rows.map((r) => (r.id === id ? { ...r, ...patch } : r)))
  const remove = (id) => onChange(rows.filter((r) => r.id !== id))
  const listeners = starterListeners(rows)

  return (
    <Stack gap="xs">
      {rows.map((row, i) => (
        <Stack key={row.id} gap={4}>
          <Group gap="xs" wrap="nowrap" align="flex-end">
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
              label={i === 0 ? labelWithInfo('Upstream', UPSTREAM_HELP) : undefined}
              aria-label={i === 0 ? undefined : `Upstream of listener ${i + 1}`}
              placeholder={upstreamPlaceholder(row.protocol)}
              value={row.upstream}
              onChange={(e) => update(row.id, { upstream: e.currentTarget.value })}
              flex={1}
            />
            <TextInput
              label={i === 0 ? labelWithInfo('Listen on', LISTEN_HELP) : undefined}
              aria-label={i === 0 ? undefined : `Listen address of listener ${i + 1}`}
              placeholder={listeners[i].auto}
              value={row.listen}
              onChange={(e) => update(row.id, { listen: e.currentTarget.value })}
              error={!!listeners[i].error}
              aria-describedby={listeners[i].error ? `listen-error-${row.id}` : undefined}
              w={190}
            />
            {rows.length > 1 && (
              <Tooltip label="Remove listener">
                <ActionIcon variant="field" aria-label={`Remove listener ${i + 1}`} onClick={() => remove(row.id)}>
                  <Trash2 size={16} aria-hidden="true" />
                </ActionIcon>
              </Tooltip>
            )}
          </Group>
          {listeners[i].error && (
            <Text id={`listen-error-${row.id}`} size="xs" c="red">
              {`Listen on, listener ${i + 1}: ${listeners[i].error}.`}
            </Text>
          )}
        </Stack>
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
