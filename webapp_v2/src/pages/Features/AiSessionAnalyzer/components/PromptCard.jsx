import { useId, useState } from 'react'
import { Group, Paper, Stack, Text } from '@mantine/core'
import { Check, SquarePen, Undo2 } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import Textarea from '@/components/Textarea'

// Whitespace does not change a prompt: the defaults are wrapped at 80 columns
// in Go, and the field shows them reflowed.
const squash = (text) => text.replace(/\s+/g, ' ').trim()
const same = (a, b) => squash(a) === squash(b)

// Joins the lines of each paragraph; a list item starts a new line.
const reflow = (text) =>
  text
    .split(/\n{2,}/)
    .map((para) => para.replace(/\n(?!\s*- )\s*/g, ' '))
    .join('\n\n')

// A prompt that replaces a built-in default. A card shows its start and
// whether it is the default or a custom one; "View and edit full prompt"
// opens the whole text. Text equal to the default saves as no prompt, so the
// rule keeps following the default. `rulesNote` names what Hoop appends.
// `bordered` is false inside a panel that already draws a border.
export default function PromptCard({ prompt, onChange, defaultPrompt, loading, rulesNote, placeholder, bordered = true }) {
  const fallback = defaultPrompt ? reflow(defaultPrompt) : ''
  // The text in the open field. Emptying it keeps the field empty, and saves
  // as the default.
  const [draft, setDraft] = useState(null)
  const fieldId = useId()

  const custom = prompt !== '' && !(fallback && same(prompt, fallback))
  const shown = prompt !== '' ? prompt : fallback

  const edit = (next) => {
    setDraft(next)
    onChange(next.trim() === '' || (fallback && same(next, fallback)) ? '' : next)
  }
  const resetToDefault = () => {
    onChange('')
    setDraft(null)
  }

  if (draft !== null) {
    return (
      <Stack gap={6}>
        <Group justify="space-between" align="center" wrap="nowrap">
          <Text component="label" htmlFor={fieldId} size="sm" fw={500}>
            Prompt
          </Text>
          <Group gap="sm" wrap="nowrap">
            {custom && (
              <Button variant="subtle" color="gray" size="xs" leftSection={<Undo2 size={14} />} onClick={resetToDefault}>
                Reset to default
              </Button>
            )}
            <Button variant="light" size="xs" leftSection={<Check size={14} />} onClick={() => setDraft(null)}>
              Done
            </Button>
          </Group>
        </Group>
        <Textarea
          id={fieldId}
          placeholder={placeholder}
          description={`${rulesNote} They cannot be changed.`}
          inputWrapperOrder={['label', 'input', 'description', 'error']}
          minRows={8}
          maxRows={20}
          autoFocus
          // Opens with the cursor at the end, where an added rule goes.
          onFocus={(e) => e.currentTarget.setSelectionRange(e.currentTarget.value.length, e.currentTarget.value.length)}
          value={draft}
          onChange={(e) => edit(e.currentTarget.value)}
        />
      </Stack>
    )
  }

  const card = (
    <Stack gap="sm">
      <Group justify="space-between" align="center" wrap="nowrap">
        <Group gap="xs" align="center">
          <Text size="sm" fw={500}>
            Prompt
          </Text>
          <Badge variant="light" color="gray">
            {custom ? 'Custom' : 'Default'}
          </Badge>
        </Group>
        <Button
          variant="transparent"
          size="xs"
          px={0}
          leftSection={<SquarePen size={14} />}
          disabled={loading && !shown}
          onClick={() => setDraft(shown)}
        >
          View and edit full prompt
        </Button>
      </Group>
      <Text size="sm" c="dimmed" lineClamp={2}>
        {shown || (loading ? 'Loading the default prompt...' : 'Failed to load the default prompt.')}
      </Text>
      <Text size="xs" c="dimmed">
        {custom ? `Customized for this rule. ${rulesNote}` : rulesNote}
      </Text>
    </Stack>
  )
  if (!bordered) return card
  return (
    <Paper withBorder variant="subtle" p="md">
      {card}
    </Paper>
  )
}
