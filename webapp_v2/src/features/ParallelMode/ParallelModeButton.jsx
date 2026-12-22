import { useState } from 'react'
import { Group, Text } from '@mantine/core'
import { FastForward, X } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import ConfirmDialog from '@/components/ConfirmDialog'
import Tooltip from '@/components/Tooltip'
import { plural } from './helpers'
import { isParallelActive, useParallelModeStore } from './store'

export default function ParallelModeButton({ source, hostRole }) {
  const count = useParallelModeStore((s) => s.selected.length)
  const active = useParallelModeStore(isParallelActive)
  const opened = useParallelModeStore((s) => s.modal.opened)
  const openModal = useParallelModeStore((s) => s.openModal)
  const cancel = useParallelModeStore((s) => s.cancel)
  const clearAll = useParallelModeStore((s) => s.clearAll)
  const [confirming, setConfirming] = useState(false)

  const label = `Parallel Mode${active ? `, ${plural(count, 'resource role')} selected` : ''}`

  return (
    <Group gap={4} wrap="nowrap">
      <Tooltip label="Parallel Mode">
        <Button
          variant="secondary"
          size="sm"
          aria-label={label}
          aria-expanded={opened}
          leftSection={<FastForward size={16} aria-hidden />}
          rightSection={
            active ? (
              <Badge color="green" variant="filled" aria-hidden>
                {count}
              </Badge>
            ) : null
          }
          onClick={() => (opened ? cancel() : openModal(source, hostRole))}
        >
          Parallel Mode
        </Button>
      </Tooltip>
      {active && (
        <Tooltip label="Clear all selections">
          <ActionIcon variant="subtle" color="gray" size="sm" aria-label="Clear all selections" onClick={() => setConfirming(true)}>
            <X size={14} />
          </ActionIcon>
        </Tooltip>
      )}
      <ConfirmDialog
        opened={confirming}
        title="Remove selections?"
        confirmLabel="Remove"
        danger
        onClose={() => setConfirming(false)}
        onConfirm={() => {
          clearAll()
          setConfirming(false)
        }}
      >
        <Text size="sm">{"This removes every selected resource role. This action can't be undone."}</Text>
      </ConfirmDialog>
    </Group>
  )
}
