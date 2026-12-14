import { Fragment, useState } from 'react';
import { Group, Paper, Pill, SimpleGrid, Stack, Text } from '@mantine/core';
import { ChevronDown, ChevronRight, Database, EyeOff, Globe, Server, ShieldCheck } from 'lucide-react';
import ActionIcon from '@/components/ActionIcon';
import ActionMenu from '@/components/ActionMenu';
import Avatar from '@/components/Avatar';
import Badge from '@/components/Badge';
import Button from '@/components/Button';
import Checkbox from '@/components/Checkbox';
import CodeSnippet from '@/components/CodeSnippet';
import List from '@/components/List';
import SimpleTable from '@/components/SimpleTable';
import Switch from '@/components/Switch';
import Table from '@/components/Table';
import Tooltip from '@/components/Tooltip';
import { Section, SubSection } from './parts';

// Table (src/components/Table) is the app's table: columns, selection and
// panels are its variations. SimpleTable shows plain values inside it, and
// List is a block of rows with no columns. Keep the "Which one" text in step
// with COMPONENTS.md.

const RESOURCES = [
  {
    name: 'pg-prod',
    sessions: 1284,
    description: 'Production Postgres for the billing service',
    icon: Database,
    type: 'PostgreSQL',
    attributes: ['team:billing', 'env:prod'],
    status: ['active', 'Online'],
    review: true,
    host: 'pg-prod.internal:5432',
    agent: 'agent-us-east',
    roles: 3,
  },
  {
    name: 'mysql-billing',
    sessions: 342,
    description: 'Read replica for reports',
    icon: Database,
    type: 'MySQL',
    attributes: ['team:billing'],
    status: ['warning', 'Reviewing'],
    review: false,
    host: 'mysql-billing.internal:3306',
    agent: 'agent-us-east',
    roles: 1,
  },
  {
    name: 'api-payments',
    sessions: 97,
    description: 'Payments HTTP API',
    icon: Globe,
    type: 'HTTP',
    attributes: ['team:payments', 'env:prod', 'pci'],
    status: ['active', 'Online'],
    review: true,
    host: 'https://payments.internal',
    agent: 'agent-eu-west',
    roles: 2,
  },
  {
    name: 'mongo-events',
    sessions: 0,
    description: 'Event store',
    icon: Server,
    type: 'MongoDB',
    attributes: [],
    status: ['inactive', 'Offline'],
    review: false,
    host: 'mongo-events.internal:27017',
    agent: 'agent-eu-west',
    roles: 0,
  },
];

const COLUMNS = [
  { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
  { key: 'attributes', label: 'Attributes', width: 'minmax(0, 1.2fr)' },
  { key: 'status', label: 'Status', width: 'max-content' },
  { key: 'review', label: 'Review', width: 'max-content' },
  { key: 'actions', label: 'Actions', width: 'max-content', align: 'end', labelHidden: true },
];

const TABLE_CODE = `import Table from '@/components/Table'

const COLUMNS = [
  { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
  { key: 'status', label: 'Status', width: 'max-content' },
  { key: 'actions', label: 'Actions', width: 'max-content', align: 'end', labelHidden: true },
]

<Table columns={COLUMNS} aria-label="Resources">
  {resources.map((resource) => (
    <Table.Row key={resource.name} onClick={() => navigate(\`/resources/\${resource.name}\`)}>
      <Table.Cell column="name">…</Table.Cell>
      <Table.Cell column="status"><Badge variant="active">Online</Badge></Table.Cell>
      <Table.Cell column="actions"><ActionMenu>…</ActionMenu></Table.Cell>
    </Table.Row>
  ))}
</Table>`;

function NameCell({ resource }) {
  const Icon = resource.icon;
  return (
    <Group gap="sm" wrap="nowrap">
      <Avatar size={32} color="indigo" variant="light">
        <Icon size={16} />
      </Avatar>
      <Stack gap={0} miw={0}>
        <Text fw={600} truncate>
          {resource.name}
        </Text>
        <Text size="xs" c="dimmed" truncate>
          {resource.description}
        </Text>
      </Stack>
    </Group>
  );
}

function Attributes({ values }) {
  if (values.length === 0) {
    return (
      <Text size="sm" c="dimmed">
        None
      </Text>
    );
  }
  return (
    <Group gap="xsAlt">
      {values.map((value) => (
        <Pill key={value}>{value}</Pill>
      ))}
    </Group>
  );
}

function RowActions({ name }) {
  return (
    <Group gap="sm" wrap="nowrap">
      <Button variant="secondary" size="sm">
        Configure
      </Button>
      <ActionMenu>
        <ActionMenu.Item>Test connection</ActionMenu.Item>
        <ActionMenu.Divider />
        <ActionMenu.Item danger>{`Delete ${name}`}</ActionMenu.Item>
      </ActionMenu>
    </Group>
  );
}

// ---------------------------------------------------------------- examples

function WhichOne() {
  return (
    <SubSection title="Which one" description="One table. Columns, selection and panels are props of it, not other components.">
      <SimpleGrid cols={{ base: 1, sm: 3 }} spacing="md">
        <Paper withBorder p="md">
          <Stack gap="xs">
            <Text fw={600}>Table</Text>
            <Text size="sm">
              The table of a page. Rows are items, cells hold anything: a name with a description, badges, a switch, buttons,
              a menu. A row can open the item, be selected or expand a panel.
            </Text>
          </Stack>
        </Paper>
        <Paper withBorder p="md">
          <Stack gap="xs">
            <Text fw={600}>SimpleTable</Text>
            <Text size="sm">
              {"Plain values inside a Table: an item's facts in its panel, a few numbers in a cell. Never a table of its own: outside a Table it throws."}
            </Text>
          </Stack>
        </Paper>
        <Paper withBorder p="md">
          <Stack gap="xs">
            <Text fw={600}>List</Text>
            <Text size="sm">
              A short block of rows with no columns: a name, a description and one action. More than that is a Table.
            </Text>
          </Stack>
        </Paper>
      </SimpleGrid>
    </SubSection>
  );
}

function Columns() {
  const [opened, setOpened] = useState(null);
  const [review, setReview] = useState(() => Object.fromEntries(RESOURCES.map((r) => [r.name, r.review])));

  return (
    <SubSection
      title="Table"
      description="A header and cells that line up, whatever they hold. A row with onClick opens the item: hover fill, focus ring, Enter. A click on a control in the row stays the control's."
    >
      <Table columns={COLUMNS} aria-label="Resources">
        {RESOURCES.map((resource) => (
          <Table.Row key={resource.name} onClick={() => setOpened(resource.name)}>
            <Table.Cell column="name">
              <NameCell resource={resource} />
            </Table.Cell>
            <Table.Cell column="attributes">
              <Attributes values={resource.attributes} />
            </Table.Cell>
            <Table.Cell column="status">
              <Badge variant={resource.status[0]}>{resource.status[1]}</Badge>
            </Table.Cell>
            <Table.Cell column="review">
              <Switch
                aria-label={`Require review on ${resource.name}`}
                checked={review[resource.name]}
                onChange={(event) => {
                  const { checked } = event.currentTarget;
                  setReview((prev) => ({ ...prev, [resource.name]: checked }));
                }}
              />
            </Table.Cell>
            <Table.Cell column="actions">
              <RowActions name={resource.name} />
            </Table.Cell>
          </Table.Row>
        ))}
      </Table>
      <Text size="sm" c="dimmed">
        {opened ? `Row clicked: ${opened}. A page opens the item here.` : 'Click a row, or Tab to one and press Enter.'}
      </Text>
      <CodeSnippet code={TABLE_CODE} variant="gray" />
    </SubSection>
  );
}

function Selection() {
  const [selected, setSelected] = useState(['pg-prod']);
  const all = RESOURCES.map((r) => r.name);
  const toggle = (name) =>
    setSelected((prev) => (prev.includes(name) ? prev.filter((n) => n !== name) : [...prev, name]));

  const columns = [
    { key: 'select', label: 'Select', width: 'max-content', labelHidden: true, control: 'checkbox' },
    { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
    { key: 'type', label: 'Type', width: 'minmax(0, 1fr)' },
    { key: 'status', label: 'Status', width: 'max-content' },
  ];

  return (
    <SubSection
      title="With selection"
      description="A checkbox column and Table.Row selected. A selected row is one gray step darker; the checkbox carries the indigo. The bulk actions sit above the table."
    >
      <Group justify="space-between" mih={40}>
        <Checkbox
          label={selected.length ? `${selected.length} selected` : 'Select all'}
          checked={selected.length === all.length}
          indeterminate={selected.length > 0 && selected.length < all.length}
          onChange={() => setSelected(selected.length === all.length ? [] : all)}
        />
        {selected.length > 0 && (
          <Group gap="sm">
            <Button variant="secondary" size="sm">
              Add Attribute
            </Button>
            <Button variant="danger-light" size="sm">
              Delete
            </Button>
          </Group>
        )}
      </Group>
      <Table columns={columns} aria-label="Resources">
        {RESOURCES.map((resource) => {
          const isSelected = selected.includes(resource.name);
          return (
            <Table.Row key={resource.name} selected={isSelected} onClick={() => toggle(resource.name)}>
              <Table.Cell column="select">
                <Checkbox aria-label={`Select ${resource.name}`} checked={isSelected} onChange={() => toggle(resource.name)} />
              </Table.Cell>
              <Table.Cell column="name">
                <NameCell resource={resource} />
              </Table.Cell>
              <Table.Cell column="type">
                <Text size="sm">{resource.type}</Text>
              </Table.Cell>
              <Table.Cell column="status">
                <Badge variant={resource.status[0]}>{resource.status[1]}</Badge>
              </Table.Cell>
            </Table.Row>
          );
        })}
      </Table>
    </SubSection>
  );
}

function Expandable() {
  const [open, setOpen] = useState(['api-payments']);
  const toggle = (name) => setOpen((prev) => (prev.includes(name) ? prev.filter((n) => n !== name) : [...prev, name]));

  const columns = [
    { key: 'toggle', label: 'Details', width: 'max-content', labelHidden: true, control: 'toggle' },
    { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
    { key: 'roles', label: 'Resource Roles', width: 'minmax(0, 1fr)' },
    { key: 'status', label: 'Status', width: 'max-content' },
  ];

  return (
    <SubSection
      title="With panels"
      description="Table.Panel is a row of its own right after its item's row, as wide as the table. The toggle is a control in the row with aria-expanded. The item's facts in the panel are a SimpleTable."
    >
      <Table columns={columns} aria-label="Resources">
        {RESOURCES.map((resource) => {
          const isOpen = open.includes(resource.name);
          const panelId = `resource-panel-${resource.name}`;
          const Chevron = isOpen ? ChevronDown : ChevronRight;
          return (
            <Fragment key={resource.name}>
              <Table.Row onClick={() => toggle(resource.name)}>
                <Table.Cell column="toggle">
                  <Tooltip label={isOpen ? 'Hide details' : 'Show details'}>
                    <ActionIcon
                      variant="subtle"
                      aria-label={`${isOpen ? 'Hide' : 'Show'} details of ${resource.name}`}
                      aria-expanded={isOpen}
                      aria-controls={panelId}
                      onClick={() => toggle(resource.name)}
                    >
                      <Chevron size={16} />
                    </ActionIcon>
                  </Tooltip>
                </Table.Cell>
                <Table.Cell column="name">
                  <NameCell resource={resource} />
                </Table.Cell>
                <Table.Cell column="roles">
                  <Text size="sm">{resource.roles === 1 ? '1 role' : `${resource.roles} roles`}</Text>
                </Table.Cell>
                <Table.Cell column="status">
                  <Badge variant={resource.status[0]}>{resource.status[1]}</Badge>
                </Table.Cell>
              </Table.Row>
              {isOpen && (
                <Table.Panel id={panelId}>
                  <SimpleTable scrollable>
                    <SimpleTable.Thead>
                      <SimpleTable.Tr>
                        <SimpleTable.Th>Type</SimpleTable.Th>
                        <SimpleTable.Th>Host</SimpleTable.Th>
                        <SimpleTable.Th>Agent</SimpleTable.Th>
                        <SimpleTable.Th ta="end">Sessions this week</SimpleTable.Th>
                      </SimpleTable.Tr>
                    </SimpleTable.Thead>
                    <SimpleTable.Tbody>
                      <SimpleTable.Tr>
                        <SimpleTable.Td>{resource.type}</SimpleTable.Td>
                        <SimpleTable.Td>{resource.host}</SimpleTable.Td>
                        <SimpleTable.Td>{resource.agent}</SimpleTable.Td>
                        <SimpleTable.Td ta="end">{resource.sessions.toLocaleString('en-US')}</SimpleTable.Td>
                      </SimpleTable.Tr>
                    </SimpleTable.Tbody>
                  </SimpleTable>
                </Table.Panel>
              )}
            </Fragment>
          );
        })}
      </Table>
    </SubSection>
  );
}

const LIST_ITEMS = [
  { name: 'Block DROP TABLE', kind: 'Guardrail', Icon: ShieldCheck },
  { name: 'Mask emails', kind: 'Live Data Masking', Icon: EyeOff },
];

function ListRows({ withIcon }) {
  return (
    <List aria-label={withIcon ? 'Guardrails with icons' : 'Guardrails'}>
      {LIST_ITEMS.map(({ name, kind, Icon }) => (
        <List.Row key={name} icon={withIcon ? <Icon size={16} /> : undefined}>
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
  );
}

function Rows() {
  return (
    <SubSection
      title="List"
      description="Not a table: a short block of rows with no columns, each a name, a description and one action. List.Row icon adds the item's icon before the name."
    >
      <Stack gap="lg">
        <ListRows />
        <ListRows withIcon />
      </Stack>
    </SubSection>
  );
}

export default function Tables() {
  return (
    <Section
      title="Tables"
      description="One Table for every table of a page. Below 48em it stacks each row; narrow the window to see it."
    >
      <WhichOne />
      <Columns />
      <Selection />
      <Expandable />
      <Rows />
    </Section>
  );
}
