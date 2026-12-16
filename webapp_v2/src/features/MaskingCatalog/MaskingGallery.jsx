import { useMemo, useState } from 'react'
import { Flex, Group, Input, Paper, SimpleGrid, Stack, Text, UnstyledButton } from '@mantine/core'
import { Search } from 'lucide-react'
import Badge from '@/components/Badge'
import Checkbox from '@/components/Checkbox'
import TextInput from '@/components/TextInput'
import EmptyState from '@/layout/EmptyState'
import classes from '@/features/GuardrailCatalog/GuardrailCatalog.module.css'
import { FRAMEWORKS, catalogRegions, filterTemplates, frameworkLabel, regionLabel, sortTemplates } from './catalog'

// Beside a template's title, on its card and in its modal, once the org has it.
export function AddedBadge() {
  return (
    <Badge color="indigo" variant="light" size="sm">
      Added
    </Badge>
  )
}

// The badges a template shows on its card and in its detail.
export function MaskingTemplateBadges({ template }) {
  return (
    <Group gap="xs">
      {template.default && (
        <Badge variant="active" size="sm">
          Default
        </Badge>
      )}
      {(template.compliance ?? []).map((f) => (
        <Badge key={f} color="gray" variant="light" size="sm">
          {frameworkLabel(f)}
        </Badge>
      ))}
    </Group>
  )
}

function TemplateCard({ template, added, onOpen }) {
  return (
    <UnstyledButton className={classes.card} onClick={() => onOpen(template)} aria-label={template.title}>
      <Paper withBorder p="md" h="100%" className={classes.surface}>
        <Stack gap="sm" h="100%" justify="space-between">
          <Stack gap={4}>
            <Group gap="xs" justify="space-between" wrap="nowrap" align="flex-start">
              <Text size="sm" fw={600}>
                {template.title}
              </Text>
              {added && <AddedBadge />}
            </Group>
            <Text size="sm" c="dimmed" lineClamp={2}>
              {template.summary}
            </Text>
          </Stack>
          <Stack gap="xs">
            <Text size="xs" c="dimmed">
              {regionLabel(template.region)}
            </Text>
            <MaskingTemplateBadges template={template} />
          </Stack>
        </Stack>
      </Paper>
    </UnstyledButton>
  )
}

const toggled = (list, item) => (list.includes(item) ? list.filter((x) => x !== item) : [...list, item])

// The data masking template gallery, laid out as the Guardrail gallery's page
// layout: filters in a side column, cards in a grid. Templates group by
// region, the market whose identifiers they mask.
export default function MaskingGallery({ templates, addedNames, onOpen }) {
  const [search, setSearch] = useState('')
  const [regions, setRegions] = useState([])
  const [frameworks, setFrameworks] = useState([])

  const regionOptions = useMemo(() => catalogRegions(templates), [templates])
  const frameworkOptions = FRAMEWORKS.map((f) => f.id).filter((id) =>
    templates.some((t) => (t.compliance ?? []).includes(id)),
  )
  const visible = sortTemplates(filterTemplates(templates, { search, regions, frameworks }))

  return (
    <Flex direction={{ base: 'column', md: 'row' }} gap="xxlAlt" align="flex-start">
      <Stack component="aside" aria-label="Filters" w={{ base: '100%', md: 260 }} gap="xlAlt">
        <TextInput
          label="Search"
          placeholder="CPF, credit card, GDPR"
          leftSection={<Search size={16} />}
          value={search}
          onChange={(e) => setSearch(e.currentTarget.value)}
        />
        <Checkbox.Group label="Region" value={regions} onChange={setRegions}>
          <Stack gap="sm" mt="sm">
            {regionOptions.map((r) => (
              <Checkbox
                key={r}
                value={r}
                label={regionLabel(r)}
                classNames={{ input: classes.toggle, label: classes.toggle }}
              />
            ))}
          </Stack>
        </Checkbox.Group>
        {frameworkOptions.length > 0 && (
          <Input.Wrapper label="Compliance" labelElement="div">
            <Group gap="xs" mt="sm">
              {frameworkOptions.map((f) => {
                const on = frameworks.includes(f)
                return (
                  <Badge
                    key={f}
                    component="button"
                    type="button"
                    size="chip"
                    tag
                    variant={on ? 'filled' : 'inactive'}
                    aria-pressed={on}
                    className={classes.toggle}
                    onClick={() => setFrameworks((cur) => toggled(cur, f))}
                  >
                    {frameworkLabel(f)}
                  </Badge>
                )
              })}
            </Group>
          </Input.Wrapper>
        )}
      </Stack>
      <Stack flex={1} miw={0} w="100%">
        {visible.length > 0 ? (
          <SimpleGrid cols={{ base: 1, sm: 2, lg: 3 }} spacing="md">
            {visible.map((t) => (
              <TemplateCard key={t.id} template={t} added={addedNames.has(t.id)} onOpen={onOpen} />
            ))}
          </SimpleGrid>
        ) : (
          <EmptyState compact title="No templates match your filters" description="Try clearing the filters." />
        )}
      </Stack>
    </Flex>
  )
}
