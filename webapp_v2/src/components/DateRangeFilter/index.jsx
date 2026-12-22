import { useState } from 'react'
import { Popover, Stack } from '@mantine/core'
import { DatePicker } from '@mantine/dates'
import { X } from 'lucide-react'
import dayjs from 'dayjs'
import Button from '@/components/Button'

const day = (value) => (value ? dayjs(value).format('DD/MM/YYYY') : '…')

// A filter-bar trigger like ValueFilter that opens a range calendar. `value` is
// [start, end] as YYYY-MM-DD or null; `onChange` gets a complete range only.
export default function DateRangeFilter({ icon: Icon, label, value, onChange, onClear }) {
  const [open, setOpen] = useState(false)
  const [draft, setDraft] = useState(null)
  const [start, end] = value ?? [null, null]
  // A URL can carry one bound; it still filters, so it shows and clears.
  const hasSelected = Boolean(start || end)

  const close = () => {
    setOpen(false)
    setDraft(null)
  }
  const clear = () => {
    onClear()
    close()
  }

  return (
    <Popover
      opened={open}
      onChange={(next) => (next ? setOpen(true) : close())}
      position="bottom-start"
      withinPortal
      trapFocus
      returnFocus
    >
      <Popover.Target>
        <Button
          variant="field"
          data-filled={hasSelected || undefined}
          onClick={() => (open ? close() : setOpen(true))}
          leftSection={<Icon size={16} />}
          rightSection={
            hasSelected ? (
              <X
                size={14}
                onClick={(event) => {
                  event.stopPropagation()
                  clear()
                }}
              />
            ) : null
          }
        >
          {hasSelected ? `${day(start)} - ${day(end)}` : label}
        </Button>
      </Popover.Target>
      <Popover.Dropdown p="xs">
        <Stack gap="xs">
          {hasSelected && (
            <Button variant="subtle" size="sm" onClick={clear} data-autofocus>
              Clear filter
            </Button>
          )}
          <DatePicker
            type="range"
            value={draft ?? [start, end]}
            onChange={(range) => {
              // The first click picks the start: hold it until the end is picked.
              if (range[0] && !range[1]) return setDraft(range)
              setDraft(null)
              if (range[0] && range[1]) {
                onChange(range)
                close()
              }
            }}
          />
        </Stack>
      </Popover.Dropdown>
    </Popover>
  )
}
