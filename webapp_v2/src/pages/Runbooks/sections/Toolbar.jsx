import { useEffect, useRef, useState } from 'react'
import { Box, Group, Indicator, Title } from '@mantine/core'
import { ChevronDown, Moon, PackagePlus, Play, Search, Sun, X } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Button from '@/components/Button'
import TextInput from '@/components/TextInput'
import Tooltip from '@/components/Tooltip'
import { ParallelModeButton, SOURCES } from '@/features/ParallelMode'
import { RUNBOOK_FORM_ID } from './RunbookForm'
import classes from '@/features/RunWorkspace/RunWorkspace.module.css'

const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent)
const RUN_SHORTCUT = isMac ? 'cmd + Enter' : 'ctrl + Enter'

// As in CLJS: an icon opens the field, which closes on blur when empty.
// Clear keeps the field and its focus; Escape clears it and returns focus to the icon.
function SearchToggle({ value, onChange }) {
  const [open, setOpen] = useState(false)
  const inputRef = useRef(null)
  const iconRef = useRef(null)
  const focusIcon = useRef(false)
  const expanded = open || Boolean(value)

  useEffect(() => {
    if (expanded || !focusIcon.current) return
    focusIcon.current = false
    iconRef.current?.focus()
  }, [expanded])

  const clear = () => {
    onChange('')
    setOpen(true)
    inputRef.current?.focus()
  }

  if (!expanded) {
    return (
      <Tooltip label="Search runbooks">
        <ActionIcon
          ref={iconRef}
          variant="subtle"
          color="gray"
          size="sm"
          aria-label="Search runbooks"
          onClick={() => setOpen(true)}
        >
          <Search size={16} />
        </ActionIcon>
      </Tooltip>
    )
  }
  return (
    <Box w={240}>
      <TextInput
        ref={inputRef}
        autoFocus
        size="xs"
        aria-label="Search runbooks"
        placeholder="Search runbooks"
        value={value}
        onChange={(e) => onChange(e.currentTarget.value)}
        onBlur={() => setOpen(false)}
        onKeyDown={(e) => {
          if (e.key !== 'Escape') return
          focusIcon.current = true
          onChange('')
          setOpen(false)
        }}
        rightSectionWidth="var(--hoop-control-height-sm)"
        rightSectionPointerEvents={value ? 'all' : 'none'}
        rightSection={
          value ? (
            <Tooltip label="Clear search">
              <ActionIcon variant="subtle" color="gray" size="xs" aria-label="Clear search" onClick={clear}>
                <X size={14} />
              </ActionIcon>
            </Tooltip>
          ) : (
            <Search size={16} aria-hidden />
          )
        }
      />
    </Box>
  )
}

export default function Toolbar({
  role,
  onPickRole,
  search,
  onSearch,
  dark,
  onToggleDark,
  metadataOpen,
  hasMetadata,
  onToggleMetadata,
  canRun,
  running,
}) {
  return (
    <Group justify="space-between" wrap="nowrap" px="md" className={classes.toolbar}>
      <Group gap="md" wrap="nowrap">
        <Title order={1} size="md">
          Runbooks
        </Title>
        <Button
          variant="secondary"
          size="sm"
          rightSection={<ChevronDown size={12} aria-hidden />}
          aria-haspopup="dialog"
          onClick={onPickRole}
        >
          {role ? role.name : 'Resource Role'}
        </Button>
      </Group>
      <Group gap="sm" wrap="nowrap">
        <SearchToggle value={search} onChange={onSearch} />
        <Tooltip label="Theme">
          <ActionIcon
            variant="subtle"
            color="gray"
            size="sm"
            aria-label={dark ? 'Use the light theme' : 'Use the dark theme'}
            aria-pressed={dark}
            onClick={onToggleDark}
          >
            {dark ? <Sun size={16} /> : <Moon size={16} />}
          </ActionIcon>
        </Tooltip>
        <Tooltip label="Metadata">
          <Indicator disabled={!hasMetadata} size={8} offset={4} color="green" processing={false}>
            <ActionIcon
              variant={metadataOpen ? 'light' : 'subtle'}
              color="gray"
              size="sm"
              aria-label="Toggle metadata panel"
              aria-expanded={metadataOpen}
              onClick={onToggleMetadata}
            >
              <PackagePlus size={16} />
            </ActionIcon>
          </Indicator>
        </Tooltip>
        <ParallelModeButton source={SOURCES.RUNBOOK} hostRole={role} />
        <Tooltip label={RUN_SHORTCUT}>
          <Button
            form={RUNBOOK_FORM_ID}
            type="submit"
            size="sm"
            leftSection={<Play size={16} />}
            disabled={!canRun}
            loading={running}
          >
            Run
          </Button>
        </Tooltip>
      </Group>
    </Group>
  )
}
