import { Stack, Text, Title } from '@mantine/core'
import Code from '@/components/Code'
import List from '@/components/List'
import Modal from '@/components/Modal'
import { shortcutText } from '../helpers'

const SECTIONS = [
  {
    title: 'Execution',
    items: [
      ['⌘ + Enter', 'Execute entire script'],
      ['⌘ + Shift + Enter', 'Execute selected text'],
    ],
  },
  {
    title: 'Navigation',
    items: [
      ['Alt + ←/→', 'Move cursor to previous/next syntax boundary'],
      ['⌘ + Shift + \\', 'Jump to matching bracket'],
    ],
  },
  {
    title: 'Editing',
    items: [
      ['Alt + ↑/↓', 'Move line up/down'],
      ['Shift + Alt + ↑/↓', 'Copy line up/down'],
      ['Alt + L', 'Select current line'],
      ['⌘ + I', 'Select parent syntax'],
      ['⌘ + [/]', 'Decrease/increase indentation'],
      ['⌘ + Alt + \\', 'Indent selection'],
      ['⌘ + Shift + K', 'Delete line'],
      ['⌘ + /', 'Toggle comment'],
      ['Alt + A', 'Toggle block comment'],
    ],
  },
]

export default function ShortcutsModal({ opened, onClose }) {
  return (
    <Modal
      opened={opened}
      onClose={onClose}
      title="Keyboard Shortcuts"
      size={450}
      closeButtonProps={{ 'aria-label': 'Close keyboard shortcuts' }}
    >
      <Stack gap="md">
        {SECTIONS.map((section) => (
          <Stack key={section.title} component="section" gap="xs" aria-label={section.title}>
            <Title order={3} size="sm">
              {section.title}
            </Title>
            <List>
              {section.items.map(([combo, description]) => (
                <List.Row key={description}>
                  <List.Cell>
                    <Text size="sm" fw={500}>
                      {description}
                    </Text>
                  </List.Cell>
                  <List.Cell>
                    <Code>{shortcutText(combo)}</Code>
                  </List.Cell>
                </List.Row>
              ))}
            </List>
          </Stack>
        ))}
      </Stack>
    </Modal>
  )
}
