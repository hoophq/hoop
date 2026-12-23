import { useState } from 'react';
import { Divider, Group, Paper, Pill, SimpleGrid, Stack, Text, ThemeIcon, Title } from '@mantine/core';
import { useDisclosure } from '@mantine/hooks';
import { ArrowRight, Calendar, Database, Plus, Rotate3d, Search, ShieldCheck, Sparkles, Trash2 } from 'lucide-react';
import Accordion from '@/components/Accordion';
import ActionIcon from '@/components/ActionIcon';
import ActionMenu from '@/components/ActionMenu';
import Alert from '@/components/Alert';
import Autocomplete from '@/components/Autocomplete';
import Avatar from '@/components/Avatar';
import Badge from '@/components/Badge';
import Button from '@/components/Button';
import Checkbox from '@/components/Checkbox';
import Code from '@/components/Code';
import CodeEditor from '@/components/CodeEditor';
import CodeSnippet from '@/components/CodeSnippet';
import ConfirmDialog from '@/components/ConfirmDialog';
import DarkScope from '@/components/DarkScope';
import DatePickerInput from '@/components/DatePickerInput';
import DocsBtnCallOut from '@/components/DocsBtnCallOut';
import List from '@/components/List';
import Modal from '@/components/Modal';
import MultiSelect from '@/components/MultiSelect';
import NumberInput from '@/components/NumberInput';
import PageLoader from '@/components/PageLoader';
import Pagination from '@/components/Pagination';
import PasswordInput from '@/components/PasswordInput';
import Radio from '@/components/Radio';
import SectionRow from '@/components/SectionRow';
import SegmentedControl from '@/components/SegmentedControl';
import Select from '@/components/Select';
import SelectionCard from '@/components/SelectionCard';
import Stepper from '@/components/Stepper';
import Switch from '@/components/Switch';
import Table from '@/components/Table';
import Tabs from '@/components/Tabs';
import TagsInput from '@/components/TagsInput';
import Textarea from '@/components/Textarea';
import TextInput from '@/components/TextInput';
import Tooltip from '@/components/Tooltip';
import ValueFilter from '@/components/ValueFilter';
import DateRangeFilter from '@/components/DateRangeFilter';
import EmptyState from '@/layout/EmptyState';
import FeatureEmptyState from '@/layout/FeatureEmptyState';
import { showSnackbar } from '@/utils/snackbar';
import ButtonPlayground from './ButtonPlayground';
import Tables from './Tables';
import { Example, Section, SubSection } from './parts';

// The app's components, from src/components (Paper, Divider, ThemeIcon and
// Pill are styled in their theme and have no wrapper). Each example prints
// the props it renders with, from the same object, so the label cannot drift.

const RESOURCES = ['pg-prod', 'pg-staging', 'mysql-billing', 'mongo-events'];

// ---------------------------------------------------------------- buttons

function Buttons() {
  return (
    <Section
      title="Buttons"
      description="Seven variants, two sizes, two shapes. Pick one of each to see the button, the JSX that writes it and what the browser draws. Hover an option to preview it."
    >
      <ButtonPlayground />

      <SubSection title="Icon buttons" description="ActionIcon: round, in a Tooltip that says what it does, with an aria-label.">
        <Group gap="lg" align="flex-end">
          {[{}, { variant: 'default' }, { variant: 'light' }, { variant: 'subtle' }, { variant: 'transparent' }, { variant: 'field' }].map(
            (props) => (
              <Example key={props.variant ?? 'filled'} props={props}>
                <Tooltip label="Add resource">
                  <ActionIcon {...props} aria-label="Add resource">
                    <Plus size={16} />
                  </ActionIcon>
                </Tooltip>
              </Example>
            )
          )}
          <Example props={{ component: 'ActionMenu' }}>
            <ActionMenu>
              <ActionMenu.Item>Configure</ActionMenu.Item>
              <ActionMenu.Divider />
              <ActionMenu.Item danger>Delete</ActionMenu.Item>
            </ActionMenu>
          </Example>
        </Group>
      </SubSection>
    </Section>
  );
}

// ---------------------------------------------------------------- inputs

const FIELD_STATES = [
  { label: 'Name', placeholder: 'pg-prod' },
  { label: 'Name', placeholder: 'pg-prod', description: 'Letters, numbers and hyphens.' },
  { label: 'Name', placeholder: 'pg-prod', required: true },
  { label: 'Name', defaultValue: 'pg prod', error: 'Name: use letters, numbers and hyphens.' },
  { label: 'Name', defaultValue: 'pg-prod', disabled: true },
];

function Inputs() {
  const [tags, setTags] = useState(['team:data']);
  const [groups, setGroups] = useState(['admin']);
  const [mode, setMode] = useState('allow');
  const [card, setCard] = useState('review');
  const [range, setRange] = useState('7');
  const [resource, setResource] = useState(null);
  const [period, setPeriod] = useState([null, null]);

  return (
    <Section
      title="Inputs"
      description="Square, from --hoop-field-radius. 40px by default; a field takes no size prop. Every field has a visible label."
    >
      <SubSection title="States" description="TextInput. The same props work on every field below.">
        <SimpleGrid cols={{ base: 1, sm: 2, md: 3 }} spacing="lg">
          {FIELD_STATES.map((props, i) => (
            <Example key={i} props={props}>
              <TextInput {...props} w="100%" />
            </Example>
          ))}
        </SimpleGrid>
      </SubSection>

      <SubSection title="Field types">
        <SimpleGrid cols={{ base: 1, sm: 2, md: 3 }} spacing="lg">
          <PasswordInput label="Password" defaultValue="hunter2-example" />
          <NumberInput label="Approvals" min={1} defaultValue={2} />
          <Select label="Resource" placeholder="Pick a resource" data={RESOURCES} />
          <MultiSelect label="Groups" data={['admin', 'auditor', 'developers']} value={groups} onChange={setGroups} />
          <TagsInput label="Attributes" value={tags} onChange={setTags} />
          <Autocomplete label="Key" placeholder="team" data={['team', 'environment', 'region']} />
          <DatePickerInput label="Start date" placeholder="Pick a date" />
          <Textarea label="Description (Optional)" placeholder="Blocks DROP TABLE on production." />
        </SimpleGrid>
      </SubSection>

      <SubSection title="Choices">
        <SimpleGrid cols={{ base: 1, sm: 2, md: 4 }} spacing="lg">
          <Stack gap="sm">
            <Checkbox label="Mask emails" defaultChecked />
            <Checkbox label="Mask phone numbers" />
            <Checkbox label="Select all" indeterminate />
            <Checkbox label="Locked" disabled />
          </Stack>
          <Radio.Group label="Action" value={mode} onChange={setMode}>
            <Stack gap="sm" mt="xsAlt">
              <Radio value="allow" label="Allow" />
              <Radio value="review" label="Require review" />
              <Radio value="block" label="Block" />
            </Stack>
          </Radio.Group>
          <Stack gap="sm">
            <Switch label="Enable integration" defaultChecked />
            <Switch label="Record sessions" />
            <Switch label="Locked" disabled />
          </Stack>
          <SegmentedControl
            value={range}
            onChange={setRange}
            data={[
              { value: '1', label: '24h' },
              { value: '7', label: '7d' },
              { value: '30', label: '30d' },
            ]}
          />
        </SimpleGrid>
      </SubSection>

      <SubSection title="A filter bar" description={'A search field, then filters. ValueFilter is a Button variant="field".'}>
        <Group gap="sm" align="flex-end">
          <TextInput label="Search" placeholder="Search by name" leftSection={<Search size={16} />} />
          <ValueFilter
            icon={Rotate3d}
            label="Resource"
            values={RESOURCES}
            selected={resource}
            onSelect={setResource}
            onClear={() => setResource(null)}
          />
          <Button variant="field" leftSection={<ShieldCheck size={16} />}>
            Type
          </Button>
          <DateRangeFilter
            icon={Calendar}
            label="Period"
            value={period}
            onChange={setPeriod}
            onClear={() => setPeriod([null, null])}
          />
        </Group>
      </SubSection>

      <SubSection title="Selection cards" description="One choice from a group. Selected is indigo.">
        <SimpleGrid cols={{ base: 1, sm: 2 }} spacing="md">
          <SelectionCard
            icon={ShieldCheck}
            title="Require review"
            description="A person approves each command before it runs."
            selected={card === 'review'}
            onClick={() => setCard('review')}
          />
          <SelectionCard
            icon={Sparkles}
            title="AI Analyzer"
            description="The AI Analyzer reads each command and flags risk."
            selected={card === 'analyzer'}
            onClick={() => setCard('analyzer')}
          />
        </SimpleGrid>
      </SubSection>
    </Section>
  );
}

// ---------------------------------------------------------------- status

function Status() {
  return (
    <Section
      title="Status and feedback"
      description="Green is success, amber is waiting, red is error, gray is off. Indigo is never a status, and a status always has a word."
    >
      <SubSection title="Badges">
        <Group gap="lg" align="flex-end">
          {[
            [{ variant: 'active' }, 'Active'],
            [{ variant: 'inactive' }, 'Deactivated'],
            [{ variant: 'warning' }, 'Reviewing'],
            [{ variant: 'danger' }, 'Failed'],
            [{ variant: 'active', dot: true }, 'Online'],
            [{ variant: 'inactive', dot: true }, 'Offline'],
          ].map(([props, label]) => (
            <Example key={label} props={props}>
              <Badge {...props}>{label}</Badge>
            </Example>
          ))}
          <Example props={{ component: 'Pill' }}>
            <Pill>team:data</Pill>
          </Example>
          <Example props={{ component: 'Avatar.Group' }}>
            <Avatar.Group>
              <Avatar size={24} color="pink" variant="light">
                <Sparkles size={14} />
              </Avatar>
              <Avatar size={24} color="gray" variant="light">
                +2
              </Avatar>
            </Avatar.Group>
          </Example>
        </Group>
      </SubSection>

      <SubSection title="Alerts">
        <SimpleGrid cols={{ base: 1, sm: 2 }} spacing="md">
          <Alert color="indigo" title="Sessions are recorded">
            Every command on pg-prod is saved for audit.
          </Alert>
          <Alert color="green" title="Agent online">
            The Agent checked in a minute ago.
          </Alert>
          <Alert color="amber" title="Waiting for review">
            An approver must accept this request.
          </Alert>
          <Alert color="red" title="Failed to save Guardrail">
            The name is already in use.
          </Alert>
        </SimpleGrid>
      </SubSection>

      <SubSection title="Toasts" description="showSnackbar, top right. Past tense, names the item.">
        <Group gap="sm">
          <Button variant="secondary" onClick={() => showSnackbar({ level: 'success', text: 'Guardrail "block-drop" saved.' })}>
            Show success
          </Button>
          <Button variant="secondary" onClick={() => showSnackbar({ level: 'info', text: 'Sessions export started.' })}>
            Show info
          </Button>
          <Button
            variant="secondary"
            onClick={() =>
              showSnackbar({ level: 'error', text: 'Failed to save Guardrail.', description: 'The name is already in use.' })
            }
          >
            Show error
          </Button>
        </Group>
      </SubSection>

      <SubSection title="Loading">
        <Paper withBorder>
          <PageLoader h={160} />
        </Paper>
      </SubSection>
    </Section>
  );
}

// ---------------------------------------------------------------- structure

const EDITOR_TEXT = `listeners:
  - name: appdb
    protocol: postgres
    listen: 0.0.0.0:15432
    upstrem: db:5432
`;

// CodeEditor: a problem on line 5 is underlined, and named beside it.
function CodeEditorExample() {
  const [text, setText] = useState(EDITOR_TEXT);
  const problems = text.includes('upstrem:')
    ? [{ line: text.split('\n').findIndex((l) => l.includes('upstrem:')) + 1, message: 'unknown field "upstrem"' }]
    : [];
  return (
    <Stack gap="xs">
      <CodeEditor label="CodeEditor" value={text} onChange={setText} problems={problems} minHeight={160} />
      <Text size="sm" c="dimmed">
        {problems.length ? `Line ${problems[0].line}: ${problems[0].message}` : 'No problems found'}
      </Text>
    </Stack>
  );
}

function Structure() {
  const [page, setPage] = useState(2);
  const [modal, { open: openModal, close: closeModal }] = useDisclosure(false);
  const [confirm, { open: openConfirm, close: closeConfirm }] = useDisclosure(false);

  return (
    <Section title="Surfaces and structure" description="Cards, lists and callouts are square. A card is white on the page.">
      <SubSection title="Paper variants" description="Pick a variant, never a color.">
        <SimpleGrid cols={{ base: 2, sm: 4 }} spacing="md">
          {[
            { withBorder: true },
            { withBorder: true, variant: 'subtle' },
            { withBorder: true, variant: 'outline' },
            { variant: 'muted' },
            { variant: 'strong' },
            { variant: 'accent' },
            { variant: 'info' },
            { variant: 'warning' },
          ].map((props) => (
            <Example key={JSON.stringify(props)} props={props}>
              <Paper {...props} p="md" w="100%">
                <Text size="sm">pg-prod</Text>
              </Paper>
            </Example>
          ))}
        </SimpleGrid>
      </SubSection>

      <SubSection title="Code">
        <SimpleGrid cols={{ base: 1, sm: 2 }} spacing="md">
          <CodeSnippet code="hoop start sidecar --config config.yaml" />
          <CodeSnippet code="psql -h pg-prod.hoop" variant="gray" />
        </SimpleGrid>
        <Group gap="sm">
          <Code>inline code</Code>
          <Code variant="accent">session.created</Code>
        </Group>
        <CodeEditorExample />
      </SubSection>

      <SubSection title="Tabs, steps and accordion">
        <Tabs defaultValue="details">
          <Tabs.List>
            <Tabs.Tab value="details">Details</Tabs.Tab>
            <Tabs.Tab value="credentials">Credentials</Tabs.Tab>
            <Tabs.Tab value="roles">Resource Roles</Tabs.Tab>
          </Tabs.List>
        </Tabs>
        <Stepper active={1}>
          <Stepper.Step label="Connect" />
          <Stepper.Step label="Configure" />
          <Stepper.Step label="Overview" />
        </Stepper>
        <Accordion defaultValue="masking">
          <Accordion.Item value="masking">
            <Accordion.Control>Live Data Masking</Accordion.Control>
            <Accordion.Panel>Masks emails and phone numbers in query results.</Accordion.Panel>
          </Accordion.Item>
          <Accordion.Item value="guardrails">
            <Accordion.Control>Guardrails</Accordion.Control>
            <Accordion.Panel>Blocks DROP TABLE on production.</Accordion.Panel>
          </Accordion.Item>
        </Accordion>
      </SubSection>

      <SubSection title="Icon tiles and dividers">
        <Group gap="md">
          <ThemeIcon variant="light">
            <Database size={16} />
          </ThemeIcon>
          <ThemeIcon variant="light" color="pink">
            <Sparkles size={16} />
          </ThemeIcon>
          <ThemeIcon>
            <ShieldCheck size={16} />
          </ThemeIcon>
        </Group>
        <Divider />
      </SubSection>

      <SubSection title="Dialogs" description="Modal for a form, ConfirmDialog with danger for what cannot be undone.">
        <Group gap="sm">
          <Button variant="secondary" onClick={openModal}>
            Open modal
          </Button>
          <Button variant="secondary" onClick={openConfirm}>
            Open confirm dialog
          </Button>
        </Group>
        <Modal opened={modal} onClose={closeModal} title="Add Attribute">
          <Stack gap="md">
            <TextInput label="Name" placeholder="team" />
            <Group justify="flex-end" gap="sm">
              <Button variant="subtle" onClick={closeModal}>
                Cancel
              </Button>
              <Button onClick={closeModal}>Save</Button>
            </Group>
          </Stack>
        </Modal>
        <ConfirmDialog
          opened={confirm}
          title="Delete Agent?"
          confirmLabel="Delete"
          danger
          onConfirm={closeConfirm}
          onClose={closeConfirm}
        >
          <Text size="sm">This action cannot be undone.</Text>
        </ConfirmDialog>
      </SubSection>

      <SubSection title="Empty state and pagination">
        <Paper withBorder>
          <EmptyState
            compact
            title="No Guardrails yet"
            description="Create a Guardrail to block risky commands."
            action={{ label: 'Create Guardrail', onClick: () => {} }}
          />
        </Paper>
        <Pagination total={8} value={page} onChange={setPage} />
      </SubSection>

      <SubSection title="Feature empty state">
        <FeatureEmptyState
          title="No Guardrails yet"
          description="Create one for your Resource Roles or Sidecar listeners."
          points={[
            { icon: ShieldCheck, title: 'Command filtering', description: 'Block dangerous commands before they run.' },
            { icon: Search, title: 'Context-aware rules', description: 'Match on the operation, the tables or the words a command holds.' },
          ]}
          action={{ label: 'Create new rule', onClick: () => {} }}
          docsUrl="https://hoop.dev/docs"
          docsLabel="Guardrails documentation"
        />
      </SubSection>
    </Section>
  );
}

// ---------------------------------------------------------------- composed

const ROWS = [
  { name: 'pg-prod', type: 'PostgreSQL', status: 'active', label: 'Online' },
  { name: 'mysql-billing', type: 'MySQL', status: 'warning', label: 'Reviewing' },
  { name: 'mongo-events', type: 'MongoDB', status: 'inactive', label: 'Offline' },
];

const LIST_PAGE_COLUMNS = [
  { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
  { key: 'type', label: 'Type', width: 'minmax(0, 1fr)' },
  { key: 'status', label: 'Status', width: 'max-content' },
  { key: 'actions', label: 'Actions', width: 'max-content', align: 'end', labelHidden: true },
];

function Composed() {
  const [page, setPage] = useState(1);
  const [resource, setResource] = useState(null);

  return (
    <Section title="Together" description="Parts composed as a page uses them: a list page and a form. Both sit on the page, with no card around them.">
      <SubSection title="A list page">
        <Stack gap="xl">
          <Group justify="space-between" align="flex-start">
            <Stack gap="sm">
              <Title order={4}>Resources</Title>
              <Text size="md" c="dimmed">
                Connect databases and APIs, then give people access.
              </Text>
            </Stack>
            <Button pill leftSection={<Plus size={16} />}>
              Add Resource
            </Button>
          </Group>
          <Group gap="sm">
            <TextInput aria-label="Search" placeholder="Search by name" leftSection={<Search size={16} />} />
            <ValueFilter
              icon={Rotate3d}
              label="Type"
              values={ROWS.map((r) => r.type)}
              selected={resource}
              onSelect={setResource}
              onClear={() => setResource(null)}
            />
          </Group>
          <Table columns={LIST_PAGE_COLUMNS} aria-label="Resources">
            {ROWS.map((row) => (
              <Table.Row key={row.name} onClick={() => {}}>
                <Table.Cell column="name">
                  <Text fw={600}>{row.name}</Text>
                </Table.Cell>
                <Table.Cell column="type">{row.type}</Table.Cell>
                <Table.Cell column="status">
                  <Badge variant={row.status}>{row.label}</Badge>
                </Table.Cell>
                <Table.Cell column="actions">
                  <Group gap="sm" wrap="nowrap">
                    <Button variant="secondary" size="sm">
                      Configure
                    </Button>
                    <ActionMenu>
                      <ActionMenu.Item>Test connection</ActionMenu.Item>
                      <ActionMenu.Divider />
                      <ActionMenu.Item danger>Delete</ActionMenu.Item>
                    </ActionMenu>
                  </Group>
                </Table.Cell>
              </Table.Row>
            ))}
          </Table>
          <Group justify="flex-end">
            <Pagination total={3} value={page} onChange={setPage} />
          </Group>
        </Stack>
      </SubSection>

      <Divider />

      <SubSection title="A form" description="SectionRow: the reason on the left, the fields on the right.">
        <Stack gap="xxlAlt">
          <SectionRow title="Identity" description="How people find this Resource.">
            <Stack gap="md">
              <TextInput label="Name" placeholder="pg-prod" />
              <Textarea label="Description (Optional)" placeholder="The production Postgres." />
            </Stack>
          </SectionRow>
          <SectionRow title="Access" description="Who can connect, and how a session is checked.">
            <Stack gap="md">
              <MultiSelect label="Groups" data={['admin', 'auditor', 'developers']} defaultValue={['developers']} />
              <Switch label="Require review" defaultChecked />
              <List>
                {[
                  ['Block DROP TABLE', 'Guardrail'],
                  ['Mask emails', 'Live Data Masking'],
                ].map(([name, kind]) => (
                  <List.Row key={name}>
                    <List.Cell>
                      <Text fw={600}>{name}</Text>
                      <Text size="xs" c="dimmed">
                        {kind}
                      </Text>
                    </List.Cell>
                    <List.Cell>
                      <Button variant="secondary" size="sm">
                        Configure
                      </Button>
                    </List.Cell>
                  </List.Row>
                ))}
              </List>
            </Stack>
          </SectionRow>
          <Group justify="flex-end" gap="sm">
            <Button variant="subtle">Cancel</Button>
            <Button>Save</Button>
          </Group>
        </Stack>
      </SubSection>

      <Divider />

      <SubSection
        title="A dark scope"
        description="DarkScope: the runbooks runner's theme toggle. Its children draw dark from DARK_TOKENS; the app stays light."
      >
        <DarkScope dark p="lg" bg="var(--hoop-surface-raised)">
          <Stack gap="md">
            <Group gap="sm">
              <Button variant="secondary" size="sm">
                seed-rb-shell-a
              </Button>
              <Button size="sm">Run</Button>
            </Group>
            <SimpleGrid cols={{ base: 1, sm: 2 }} spacing="lg">
              <TextInput label="service" description="Service to check" placeholder="billing-api" />
              <Select label="env" data={['staging', 'production']} defaultValue="staging" />
            </SimpleGrid>
          </Stack>
        </DarkScope>
      </SubSection>
    </Section>
  );
}

export default function Components() {
  return (
    <Stack gap="xxlAlt">
      <Buttons />
      <Inputs />
      <Status />
      <Structure />
      <Tables />
      <Composed />
    </Stack>
  );
}
