import { Group, Loader, Text, UnstyledButton, VisuallyHidden } from '@mantine/core'
import { Check, ChevronDown, Clock, Keyboard, TriangleAlert } from 'lucide-react'
import Select from '@/components/Select'
import Tooltip from '@/components/Tooltip'
import { timeElapsed } from '@/features/RunWorkspace/helpers'
import { LANGUAGE_OPTIONS, SAVE_STATUS } from '../helpers'
import classes from '../Terminal.module.css'

const NOT_SAVED_TIPS = {
  [SAVE_STATUS.NOT_SAVED]:
    'This script is too large for browser storage. It runs normally, but reloading the page restores your last saved draft instead.',
  [SAVE_STATUS.SAVE_FAILED]:
    'This draft could not be saved to browser storage. It runs normally, but reloading the page restores your last saved draft instead.',
}

function SavedStatus({ status }) {
  if (status === SAVE_STATUS.SAVED) {
    return (
      <Group gap="xsAlt" wrap="nowrap" role="status" aria-live="polite">
        <Check size={16} color="var(--mantine-color-green-filled)" aria-hidden />
        <Text size="xs" c="dimmed">
          Saved
        </Text>
      </Group>
    )
  }
  if (status === SAVE_STATUS.EDITED) {
    return (
      <Group gap="xsAlt" wrap="nowrap" role="status" aria-live="polite">
        <Loader size={12} color="gray" />
        <Text size="xs" c="dimmed" fs="italic">
          Edited
        </Text>
      </Group>
    )
  }
  return (
    <Tooltip label={NOT_SAVED_TIPS[status]} multiline w={280}>
      <Group gap="xsAlt" wrap="nowrap" role="status" aria-live="polite">
        <TriangleAlert size={16} color="var(--mantine-color-orange-filled)" aria-hidden />
        <Text size="xs" c="dimmed">
          Draft not saved
        </Text>
      </Group>
    </Tooltip>
  )
}

function announcement(exec) {
  if (exec.status === 'loading') return 'Script executing...'
  if (exec.status === 'failure') return 'Script execution failed'
  if (exec.status === 'success' && exec.data?.execution_time) {
    return `Script execution complete. Execution time: ${timeElapsed(exec.data.execution_time)}`
  }
  return ''
}

export default function Footer({ saveStatus, exec, language, onLanguageChange, onOpenShortcuts }) {
  const executionTime = exec.data?.execution_time
  return (
    <>
      <VisuallyHidden role="status" aria-live="assertive" aria-atomic="true">
        {announcement(exec)}
      </VisuallyHidden>
      <Group component="footer" justify="space-between" wrap="nowrap" p="smAlt" className={classes.footer} aria-label="Editor status">
        <Group gap="smAlt" wrap="nowrap">
          <SavedStatus status={saveStatus} />
          {executionTime ? (
            <Group gap="xsAlt" wrap="nowrap">
              <Clock size={16} aria-hidden />
              <Text size="xs" c="dimmed">{`Last execution time ${timeElapsed(executionTime)}`}</Text>
            </Group>
          ) : null}
        </Group>
        <Group gap="sm" wrap="nowrap" pr="sm">
          <UnstyledButton className={classes.footerAction} onClick={onOpenShortcuts} aria-label="Keyboard shortcuts">
            <Group gap="xsAlt" wrap="nowrap">
              <Keyboard size={16} aria-hidden />
              <Text size="xs" c="inherit">
                Shortcuts
              </Text>
            </Group>
          </UnstyledButton>
          <Select
            variant="unstyled"
            size="xs"
            w={90}
            rightSection={<ChevronDown size={14} aria-hidden />}
            rightSectionWidth={20}
            rightSectionPointerEvents="none"
            classNames={{ input: classes.languageInput, section: classes.languageInput }}
            aria-label="Script language"
            data={LANGUAGE_OPTIONS}
            value={language}
            onChange={(value) => value && onLanguageChange(value)}
            allowDeselect={false}
            comboboxProps={{ withinPortal: true }}
          />
        </Group>
      </Group>
    </>
  )
}
