import { Group, Indicator, Title } from '@mantine/core'
import { ChevronDown, CircleHelp, Moon, PackagePlus, Play, Search, Sun } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Button from '@/components/Button'
import Tooltip from '@/components/Tooltip'
import { ParallelModeButton, SOURCES } from '@/features/ParallelMode'
import workspace from '@/features/RunWorkspace/RunWorkspace.module.css'
import { RUN_SHORTCUT_LABEL, modKey } from '../helpers'
import FeaturesIndicator from './FeaturesIndicator'
import SkipTo from './SkipTo'

const HELP_URL = 'https://help.hoop.dev'

function roleLabel(role, parallel) {
  if (parallel) return 'Resource Roles'
  return role ? role.name : 'Resource Role'
}

function roleAriaLabel(role, parallel) {
  if (parallel) return 'Resource Roles - parallel mode active'
  return role ? `Selected a resource role: ${role.name}. Click to change` : 'Select a resource role'
}

export default function Toolbar({
  role,
  parallel,
  onPickRole,
  dark,
  onToggleDark,
  metadataOpen,
  hasMetadata,
  onToggleMetadata,
  canRun,
  running,
  onRun,
}) {
  return (
    <Group justify="space-between" wrap="nowrap" px="md" className={workspace.toolbar}>
      <Group gap="md" wrap="nowrap" miw={0}>
        <Title order={1} size="md">
          Terminal
        </Title>
        <Button
          variant="secondary"
          size="sm"
          rightSection={<ChevronDown size={12} aria-hidden />}
          aria-haspopup="dialog"
          aria-label={roleAriaLabel(role, parallel)}
          disabled={parallel}
          onClick={onPickRole}
        >
          {roleLabel(role, parallel)}
        </Button>
        <FeaturesIndicator role={role} />
        <SkipTo selector="[data-terminal-editor]">Skip to editor</SkipTo>
      </Group>
      <Group gap="sm" wrap="nowrap">
        <Tooltip label="Search">
          <ActionIcon
            variant="subtle"
            color="gray"
            size="sm"
            aria-label="Search resource roles"
            disabled={parallel}
            onClick={onPickRole}
          >
            <Search size={16} />
          </ActionIcon>
        </Tooltip>
        <Tooltip label="Help">
          <ActionIcon
            variant="subtle"
            color="gray"
            size="sm"
            aria-label="Open help documentation"
            component="a"
            href={HELP_URL}
            target="_blank"
            rel="noreferrer"
          >
            <CircleHelp size={16} />
          </ActionIcon>
        </Tooltip>
        <Tooltip label="Theme">
          <ActionIcon
            variant="subtle"
            color="gray"
            size="sm"
            aria-label={dark ? 'Switch to light theme' : 'Switch to dark theme'}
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
        <ParallelModeButton source={SOURCES.TERMINAL} hostRole={role} />
        <Tooltip label={RUN_SHORTCUT_LABEL()}>
          <Button
            size="sm"
            leftSection={<Play size={16} />}
            id="run-button"
            aria-label={`Run script (${modKey()}+Enter)`}
            disabled={!canRun}
            loading={running}
            data-run-button
            onClick={onRun}
          >
            Run
          </Button>
        </Tooltip>
      </Group>
    </Group>
  )
}
