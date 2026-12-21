import { useMemo } from 'react'
import { Grid, Group, Stack, Text } from '@mantine/core'
import { CircleCheck, CircleX, LoaderCircle, TriangleAlert } from 'lucide-react'
import Alert from '@/components/Alert'
import CodeEditor from '@/components/CodeEditor'
import List from '@/components/List'
import { placeProblems } from '../yamlProblems'
import YamlBoundRules from './YamlBoundRules'

// The result of the last check, in words: a status is never a color alone.
function CheckStatus({ check, count }) {
  if (check.status === 'checking') {
    return (
      <Group gap={6} c="dimmed">
        <LoaderCircle size={16} aria-hidden="true" />
        <Text size="sm">Checking the configuration</Text>
      </Group>
    )
  }
  if (check.status === 'failed') {
    return (
      <Group gap={6} c="orange">
        <TriangleAlert size={16} aria-hidden="true" />
        <Text size="sm">The check could not run. Saving checks the configuration again.</Text>
      </Group>
    )
  }
  if (count === 0) {
    return (
      <Group gap={6} c="green">
        <CircleCheck size={16} aria-hidden="true" />
        <Text size="sm">No problems found</Text>
      </Group>
    )
  }
  return (
    <Group gap={6} c="red">
      <CircleX size={16} aria-hidden="true" />
      <Text size="sm" fw={600}>
        {count === 1 ? '1 problem' : `${count} problems`}
      </Text>
    </Group>
  )
}

/**
 * The editor and what sits beside it: the result of the last check, the
 * problems the editor can put on a line (marked in the text and listed by
 * line), the ones it cannot (above the text), and the rules Hoop adds.
 */
export default function YamlEditorPanel({ sidecar, text, onChange, check, readOnly }) {
  const placed = useMemo(() => placeProblems(text, check.problems), [text, check.problems])
  const count = check.problems.length

  return (
    <Grid gutter="xl">
      <Grid.Col span={{ base: 12, md: 8 }}>
        <Stack gap="sm">
          <CheckStatus check={check} count={count} />
          {placed.unlined.length > 0 && (
            <Alert color="red" icon={<TriangleAlert size={16} />} title="Hoop refuses this configuration">
              <Stack gap={4}>
                {placed.unlined.map((p) => (
                  <Text key={p} size="sm">
                    {p}
                  </Text>
                ))}
              </Stack>
            </Alert>
          )}
          <CodeEditor
            value={text}
            onChange={onChange}
            problems={placed.lined}
            readOnly={readOnly}
            label={`Configuration of ${sidecar.name}, as YAML`}
            minHeight={480}
          />
        </Stack>
      </Grid.Col>
      <Grid.Col span={{ base: 12, md: 4 }}>
        <Stack gap="xl">
          {placed.lined.length > 0 && (
            <Stack gap="sm">
              <Text fw={600}>Problems</Text>
              <List>
                {placed.lined.map((p) => (
                  <List.Row key={`${p.line}/${p.message}`}>
                    <List.Cell>
                      <Text size="xs" c="dimmed" ff="monospace">
                        {`Line ${p.line}`}
                      </Text>
                      <Text size="sm">{p.message}</Text>
                    </List.Cell>
                  </List.Row>
                ))}
              </List>
            </Stack>
          )}
          <YamlBoundRules sidecar={sidecar} />
        </Stack>
      </Grid.Col>
    </Grid>
  )
}
