import { Fragment, useState } from 'react'
import { Box, Divider, Group, Input, Stack, Text, Title } from '@mantine/core'
import { Plus, Trash2 } from 'lucide-react'
import Accordion from '@/components/Accordion'
import ActionIcon from '@/components/ActionIcon'
import Tooltip from '@/components/Tooltip'
import Autocomplete from '@/components/Autocomplete'
import Button from '@/components/Button'
import MultiSelect from '@/components/MultiSelect'
import NumberInput from '@/components/NumberInput'
import SegmentedControl from '@/components/SegmentedControl'
import Select from '@/components/Select'
import Switch from '@/components/Switch'
import TagsInput from '@/components/TagsInput'
import TextInput from '@/components/TextInput'
import { getPath, integerInput, protocolOptions } from '../listeners'
import { LISTENER_FIELDS, appliesTo, sourceApplies } from '../schema'
import classes from './ListenerForm.module.css'

// A group inside a section. Its title sits between the section title (18px)
// and the field labels (14px/700), or it reads as one more label.
function Block({ title, description, children }) {
  return (
    <Stack gap="md">
      <Stack gap={4}>
        <Title order={5} fw={600}>
          {title}
        </Title>
        {description && (
          <Text size="sm" c="dimmed">
            {description}
          </Text>
        )}
      </Stack>
      {children}
    </Stack>
  )
}

function MapInput({ field, value, onChange, ...wrapper }) {
  // Rows live here so a row whose key is still empty survives a keystroke.
  const [rows, setRows] = useState(() => Object.entries(value ?? {}))
  const commit = (next) => {
    setRows(next)
    const entries = next.filter(([k]) => k.trim())
    onChange(entries.length ? Object.fromEntries(entries) : undefined)
  }
  const setRow = (i, row) => commit(rows.map((r, j) => (j === i ? row : r)))

  return (
    <Input.Wrapper label={field.label} {...wrapper}>
      <Stack gap="xs" mt={4}>
        {rows.map(([k, v], i) => (
          <Group key={i} gap="xs" wrap="nowrap">
            <TextInput
              flex={1}
              placeholder={field.placeholder}
              value={k}
              onChange={(e) => setRow(i, [e.currentTarget.value, v])}
            />
            {field.enum ? (
              <Select
                w={160}
                data={field.enum}
                value={v || null}
                allowDeselect={false}
                onChange={(next) => setRow(i, [k, next])}
              />
            ) : (
              <TextInput w={160} value={v} onChange={(e) => setRow(i, [k, e.currentTarget.value])} />
            )}
            <Tooltip label={k ? `Remove ${k}` : 'Remove entry'}>
              <ActionIcon
                variant="subtle"
                color="gray"
                aria-label={k ? `Remove ${k}` : 'Remove entry'}
                onClick={() => commit(rows.filter((_, j) => j !== i))}
              >
                <Trash2 size={16} />
              </ActionIcon>
            </Tooltip>
          </Group>
        ))}
        <Button
          variant="subtle"
          size="sm"
          w="fit-content"
          leftSection={<Plus size={14} />}
          onClick={() => commit([...rows, ['', field.enum?.[0] ?? '']])}
        >
          Add
        </Button>
      </Stack>
    </Input.Wrapper>
  )
}

// An open enum suggests its values and accepts any other.
function ListInput({ field, value, onChange, ...props }) {
  if (field.enum && !field.open) return <MultiSelect data={field.enum} value={value ?? []} onChange={onChange} {...props} />
  // An exact list is an argument vector: a comma is part of an item, and an
  // item can repeat.
  const exact = field.exact ? { allowDuplicates: true, splitChars: [] } : {}

  return (
    <TagsInput
      placeholder={field.placeholder}
      data={field.enum}
      value={value ?? []}
      onChange={onChange}
      {...exact}
      {...props}
    />
  )
}

// An object's fields. A presence block adds the switch that creates or removes it.
function ObjectBody({ field, path, form, setField, errors }) {
  const inner = <Fields fields={field.fields ?? []} prefix={path} form={form} setField={setField} errors={errors} />
  if (!field.presence) return inner
  const on = getPath(form, path) !== undefined
  return (
    <Stack gap="md">
      <Switch
        label={field.label}
        description={field.help}
        error={errors[path]}
        checked={on}
        onChange={(e) => setField(path, e.currentTarget.checked ? {} : undefined)}
      />
      {on && inner}
    </Stack>
  )
}

// A list of objects: the fields of each item, then the button that adds one.
function ItemsInput({ field, path, form, setField, errors }) {
  // MapInput keeps its rows in state, so an index key alone would show a
  // removed item's rows on its neighbour.
  const [version, setVersion] = useState(0)
  const items = getPath(form, path) ?? []

  const remove = (index) => {
    const next = items.filter((_, i) => i !== index)
    setField(path, next.length ? next : undefined)
    setVersion((v) => v + 1)
  }

  return (
    <Block title={field.label} description={field.help}>
      {items.map((item, i) => {
        const title = item.name || `Entry ${i + 1}`
        return (
          <Stack key={`${version}-${i}`} gap="md">
            {i > 0 && <Divider />}
            <Group justify="space-between">
              <Text fw={600}>{title}</Text>
              <Tooltip label={`Remove ${title}`}>
                <ActionIcon variant="subtle" color="gray" aria-label={`Remove ${title}`} onClick={() => remove(i)}>
                  <Trash2 size={16} />
                </ActionIcon>
              </Tooltip>
            </Group>
            <Fields fields={field.fields ?? []} prefix={`${path}.${i}`} form={form} setField={setField} errors={errors} />
          </Stack>
        )
      })}
      <Button
        variant="subtle"
        size="sm"
        w="fit-content"
        leftSection={<Plus size={14} />}
        onClick={() => setField(path, [...items, {}])}
      >
        Add
      </Button>
    </Block>
  )
}

// One schema field, with the input its type calls for. Exported for its test,
// which reads the props it gives the input.
export function Field({ field, path, form, setField, errors, capabilities }) {
  const value = getPath(form, path)
  const set = (v) => setField(path, v)
  const common = { label: field.label, description: field.help, error: errors[path] }
  // Hint under the input. Not for Switch, which forwards unknown props to the DOM.
  const hinted = { ...common, inputWrapperOrder: ['label', 'input', 'description', 'error'] }

  if (field.type === 'object') {
    const body = <ObjectBody field={field} path={path} form={form} setField={setField} errors={errors} />
    if (field.presence) return body
    return (
      <Block title={field.label} description={field.help}>
        {body}
      </Block>
    )
  }

  if (path === 'protocol') {
    return <Select {...hinted} required data={protocolOptions(value, capabilities)} value={value || null} onChange={set} allowDeselect={false} />
  }

  switch (field.type) {
    case 'string':
      if (field.enum && field.open) {
        return (
          <Autocomplete
            {...hinted}
            required={field.required}
            placeholder={field.placeholder}
            data={field.enum}
            value={value ?? ''}
            onChange={set}
          />
        )
      }
      // Without a default no option is the stored one, and a SegmentedControl
      // always shows one as selected.
      if (field.enum?.length <= 3 && field.default) {
        return (
          <Input.Wrapper {...hinted} required={field.required}>
            {/* A block, or the control shares the label's line. */}
            <Box mt={4}>
              <SegmentedControl
                w="fit-content"
                value={value || field.default || field.enum[0]}
                onChange={set}
                data={field.enum.map((v) => ({ value: v, label: ENUM_LABELS[path]?.[v] ?? v }))}
              />
            </Box>
          </Input.Wrapper>
        )
      }
      if (field.enum) {
        return (
          <Select
            {...hinted}
            required={field.required}
            data={field.enum}
            value={value || field.default || null}
            onChange={set}
            allowDeselect={false}
          />
        )
      }
      return (
        <TextInput
          {...hinted}
          required={field.required}
          placeholder={field.placeholder}
          value={value ?? ''}
          onChange={(e) => set(e.currentTarget.value)}
        />
      )
    case 'integer':
      return <NumberInput {...hinted} min={field.min ?? 0} value={value ?? 0} onChange={(v) => set(integerInput(v))} />
    case 'boolean':
      return <Switch {...common} checked={value === true} onChange={(e) => set(e.currentTarget.checked)} />
    case 'list':
      if (field.presence) {
        const on = value !== undefined
        return (
          <Stack gap="xs">
            <Switch {...common} checked={on} onChange={(e) => set(e.currentTarget.checked ? [] : undefined)} />
            {on && <ListInput field={field} value={value} onChange={set} />}
          </Stack>
        )
      }
      return <ListInput field={field} value={value} onChange={set} {...hinted} />
    case 'map':
      return <MapInput field={field} value={value} onChange={set} {...hinted} />
    case 'items':
      return <ItemsInput field={field} path={path} form={form} setField={setField} errors={errors} />
    default:
      return (
        <Input.Wrapper
          label={field.label}
          description={`This form cannot edit a ${field.type} setting yet; its value is kept as it is.`}
        />
      )
  }
}

function Fields({ fields, prefix, form, ...rest }) {
  // A pool entry shows the fields of its own source only.
  const scope = prefix ? getPath(form, prefix) : form

  return (
    <Stack gap="md">
      {fields
        .filter((f) => appliesTo(f, form.protocol) && sourceApplies(f, scope?.source))
        .map((f) => {
          const path = prefix ? `${prefix}.${f.key}` : f.key
          return <Field key={path} field={f} path={path} form={form} {...rest} />
        })}
    </Stack>
  )
}

// A caption over its fields, single column: the form sits in a card, so the
// two-column SectionRow the other pages use would leave the fields a narrow
// strip on the right.
function Section({ title, description, children }) {
  return (
    <Stack gap="md">
      <Stack gap={4}>
        <Text size="sm" fw={500} c="dimmed" tt="uppercase">
          {title}
        </Text>
        {description && (
          <Text size="sm" c="dimmed">
            {description}
          </Text>
        )}
      </Stack>
      {children}
    </Stack>
  )
}

function Heading({ title }) {
  return (
    <Group justify="space-between" wrap="nowrap">
      <Text size="lg" fw={700}>
        {title}
      </Text>
      <Text fw={500} c="dimmed">
        Optional
      </Text>
    </Group>
  )
}

const ENUM_LABELS = { network: { tcp: 'TCP port', unix: 'Unix socket' } }

const IDENTITY = ['name', 'protocol']
const ADDRESSES = ['network', 'listen', 'upstream']
const pick = (fields, keys) => keys.map((k) => fields.find((f) => f.key === k)).filter(Boolean)

/**
 * The fields of one listener, rendered from the sidecar schema, with no
 * chrome of its own. `form` and `errors` come from ../listeners.
 * `features` is the Feature settings panel, built by the caller from the stored document.
 */
export default function ListenerForm({ form, setField, errors, features, capabilities }) {
  const ctx = { form, setField, errors, capabilities }
  const visible = LISTENER_FIELDS.filter((f) => appliesTo(f, form.protocol))
  const basic = visible.filter((f) => f.basic)
  const identity = pick(basic, IDENTITY)
  const addresses = [...pick(basic, ADDRESSES), ...basic.filter((f) => ![...IDENTITY, ...ADDRESSES].includes(f.key))]
  // A required block (ssh) is part of what makes the listener work: its fields
  // join the addresses, and its own blocks get a section each.
  const required = visible.filter((f) => !f.basic && f.type === 'object' && f.required)
  const subBlocks = required.flatMap((f) =>
    (f.fields ?? [])
      .filter((c) => c.type === 'object' && appliesTo(c, form.protocol))
      .map((c) => ({ field: c, path: `${f.key}.${c.key}` })),
  )
  const advanced = visible.filter((f) => !f.basic && !required.includes(f))
  const scalars = advanced.filter((f) => f.type !== 'object')
  const blocks = advanced.filter((f) => f.type === 'object')

  return (
    <Stack gap="xl">
      <Section
        title="Identity"
        description="The name follows this listener into every log line and audit event, so renaming it splits that history. The protocol picks the codec that reads its traffic."
      >
        <Fields fields={identity} prefix="" {...ctx} />
      </Section>

      <Section
        title="Addresses"
        description="Two ends of one listener: where clients reach the sidecar, and where the sidecar reaches your resource. A unix socket opens no port, so filesystem permissions decide who can connect."
      >
        <Stack gap="md">
          <Fields fields={addresses} prefix="" {...ctx} />
          {required.map((f) => (
            <Fields key={f.key} fields={(f.fields ?? []).filter((c) => c.type !== 'object')} prefix={f.key} {...ctx} />
          ))}
        </Stack>
      </Section>

      {subBlocks.map(({ field, path }) => (
        <Section key={path} title={field.label} description={field.help}>
          <ObjectBody field={field} path={path} {...ctx} />
        </Section>
      ))}

      {(advanced.length > 0 || features) && (
        <Accordion
          multiple
          defaultValue={['features']}
          variant="default"
          chevronPosition="left"
          classNames={{ item: classes.item, control: classes.control, label: classes.label, content: classes.content }}
        >
          {advanced.length > 0 && (
            <Accordion.Item value="advanced">
              <Accordion.Control>
                <Heading title="Advanced settings" />
              </Accordion.Control>
              <Accordion.Panel>
                <Stack gap="lg">
                  {scalars.length > 0 && <Fields fields={scalars} prefix="" {...ctx} />}
                  {blocks.map((f, i) => (
                    <Fragment key={f.key}>
                      {(i > 0 || scalars.length > 0) && <Divider />}
                      <Field field={f} path={f.key} {...ctx} />
                    </Fragment>
                  ))}
                </Stack>
              </Accordion.Panel>
            </Accordion.Item>
          )}
          {features && (
            <Accordion.Item value="features">
              <Accordion.Control>
                <Heading title="Feature settings" />
              </Accordion.Control>
              <Accordion.Panel>{features}</Accordion.Panel>
            </Accordion.Item>
          )}
        </Accordion>
      )}
    </Stack>
  )
}
