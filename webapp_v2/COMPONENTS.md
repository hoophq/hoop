# Component Catalog

## Strategy — We own every component

App code **never imports UI primitives directly from Mantine**. Every primitive (Table, Button, TextInput, Badge, …) is wrapped in `src/components/` before being used in pages or layout. This makes the visual layer centrally owned, easy to audit, and Storybook-ready.

**Rule of thumb:** if a component doesn't have a wrapper in this catalog yet, create one before using it in more than one place.

Before creating a new component, check this list. Re-use what already exists.

To see every component and token as it renders, run `npm run design`
(`design-system/`, dev only). A new wrapper gets an example there.

## Button

Eight variants, two sizes, two shapes (`src/components/Button`). A call site
names a variant, never a Mantine variant, a `color` or a `radius`: the wrapper
throws on anything else, and `test/buttonUsage.test.js` finds it first.

| `variant` | When |
|---|---|
| *(none)* / `primary` | The main action of a view. One per view. |
| `secondary` | A second action, a row action ("Configure"). |
| `subtle` | A quiet action: Cancel, a back link. |
| `outline` | An action that needs an edge but not a fill. |
| `outline-gray` | A neutral action beside indigo ones: white, with a gray edge and label. |
| `danger` | A destructive action that cannot be undone. |
| `danger-light` | A softer destructive action: remove, revoke. |
| `warning-light` | The action in a warning that clears it: connect, authorize ("Connect Google account"). |
| `field` | Not a look: the filter trigger beside a field (`ValueFilter`, `FilterPopover`). |

- **Square is the main button.** Pass no shape prop.
- **`pill` catches the eye.** Only for the add action in a page header, alone
  and away from a form, and the same action in its empty state (`EmptyState`
  and `NewRuleButton` set it). A feature's empty state (`FeatureEmptyState`)
  is square: its action and its docs button. One exception: the sidebar license
  card (`layout/Sidebar/LicenseCta.jsx`). It is not a precedent: a button in any
  other card or in the sidebar is square.
- **Two sizes:** no size (40px) or `size="sm"` (32px) for dense places: a table
  row, a card header, a dialog. No `xs`, `lg` or `compact-*`.

```jsx
<Button pill leftSection={<Plus size={16} />} onClick={goCreate}>Create Guardrail</Button>
<Button variant="secondary" size="sm">Configure</Button>
<Button variant="subtle" onClick={close}>Cancel</Button>
<Button variant="danger" onClick={remove}>Delete</Button>
```

## Control size scale — ActionIcon and every input

Buttons take only the default and `sm` (see Button). Icon buttons and inputs
share one 4-step height scale, owned by the theme
(`--hoop-control-height-*` in `src/theme.js` `cssVariablesResolver`, applied by
the vars resolvers in `src/components/{Button,ActionIcon,Input}/theme.js`).
Text size pairs with height: 24px↔12px text, 32px↔14, 40px↔16, 48px↔18.

| `size` | Height | When |
|---|---|---|
| *(none)* / `md` | 40px | **Default — do not pass a size prop** |
| `xs` | 24px | Micro affordances in dense chrome |
| `sm` | 32px | Compact contexts: table row-action buttons, icon buttons in tight slots (e.g. an input `rightSection`). Inputs stay at the default — no small fields in the app. Two exceptions, both drawn so in the Figma: a value that edits in place inside a text row (the sidecar Global settings) takes `xs` so the row keeps its height when Edit opens it, and the search in a table's title row (the sidecar listeners) takes `xs` to sit on the title's line. A list's filter bar (`/resources`) takes `sm` on every control, search included, and `ConfirmDialog` takes `sm` on its buttons, as do "Add New Role" in the Configure Resource header and Done in `TestConnectionModal`. |
| `lg` | 48px | Prominent/hero actions |

Rules:
- **Never pass `size` for the regular 40px control** — the theme default handles it.
- `xs`, `sm`, and `lg` are the only variants on ActionIcon and input-family
  components. Do not use `xl` or numeric sizes. Button takes `sm` only.
- **Never pass `radius`** on these components — `defaultRadius` is 0: what has no shape rule is square.
  Button is square (`--hoop-button-radius`); a `pill` Button is round (`--hoop-pill-radius`). ActionIcon is round (`--hoop-pill-radius`).
  Paper and Card are square: their corners come from
  `--hoop-card-radius` and a `radius` prop is ignored.
  Their fill is white, from `--hoop-card-bg`; a `variant` sets its own.
  Tabs are square (`--hoop-tab-radius`, `components/Tabs/theme.js`).
  ThemeIcon too, from `--hoop-icon-radius`. A callout is square:
  `Alert`, and a `Paper` with `data-callout`, use `--hoop-callout-radius` (0).
  Checkbox is square (`--hoop-field-radius`, `components/Checkbox/theme.js`).
  SegmentedControl is square (`--hoop-tab-radius`); Pagination numbers are circles
  (`--hoop-pill-radius`).
- A button next to an input is square: `<Button variant="field">`, or
  `<ActionIcon variant="field">` for an icon alone. Both default to 40px and align.
- A filter trigger next to a `Select` takes `<Button variant="field">`: input
  surface, border and placeholder color. Add `data-filled` once it holds a value.

---

## Reusable Components (`src/components/`)

### `PageLoader`
Full-page or contained loading state with optional error display.
```jsx
import PageLoader from '@/components/PageLoader'

<PageLoader />                    // centered spinner, default height
<PageLoader h={400} />           // fixed height container
<PageLoader overlay />            // fixed full-screen overlay
<PageLoader error="message" />   // error state with icon
```
Do not hold it up after the data arrives; a short blink is fine.

### `AuthPageLoader`
Full-screen dark loading state for auth-flow routes (login redirect, OAuth callbacks, session verification). Auth screens are always dark — there is no light variant — so the dark styling is baked in. For loaders inside the (light) app shell, use `PageLoader`.
```jsx
import AuthPageLoader from '@/components/AuthPageLoader'

<AuthPageLoader message="Verifying authentication..." />
<AuthPageLoader
  error
  message="Authentication failed"
  description="Redirecting to login..."
/>
```

### `EmptyState` (`src/layout/EmptyState/`)
Empty list / zero-data state: illustration, title, description, and optional CTA.
```jsx
import EmptyState from '@/layout/EmptyState'

<EmptyState
  title="No agents yet"
  description="Set up your first agent to connect resources."
  action={{ label: 'Setup new Agent', onClick: () => navigate('/agents/new') }}
/>

// Empty result inside a page that already renders its own header and filters
<EmptyState
  compact
  title="No Guardrails match your filters"
  description="Try clearing the filter above."
/>
```
`action` is optional — omit when the user has no permission to create. It is
`{ label, onClick }`, or an element when the create action is a menu (`NewRuleButton`).
The create button lives in the empty state while the list is empty, and in the
page header once the list has items: never both.
`compact` tightens the vertical space (drops the 50vh floor, smaller padding
and gap; the illustration is unchanged) for an empty result rendered below a
page header, callout or filter bar rather than as the whole screen.
Optional `docsUrl` + `docsLabel` append a documentation line.

### `FeatureEmptyState` (`src/layout/FeatureEmptyState/`)
Empty state of a feature with no data yet. It replaces the full-page
`FeaturePromotion`: the page header stays above it, and the three points of
the feature show as a plain list. Left aligned, no illustration.
```jsx
import FeatureEmptyState from '@/layout/FeatureEmptyState'
import { ListTodo } from 'lucide-react'

<FeatureEmptyState
  title="No Approval rules yet"
  description="Create a rule to require an approval before access."
  points={[{ icon: ListTodo, title: 'Just-in-time access', description: '…' }]}
  action={{ label: 'Create Approval rule', onClick: goCreate }}
  docsUrl={docsUrl.features.accessRequests}
  docsLabel="Approval rules documentation"
/>
```
`points` is `[{ icon, title, description }]` with `icon` a lucide component.
`action` is `{ label, onClick, disabled }`, drawn as a square primary Button,
or an element for a create menu (`NewRuleButton pill={false}`) or an action
with a dialog. Omit it when the user cannot create yet (no provider). Both
buttons are square and 40px: the docs button takes `size="md"`.
Used by Access Requests, Access Control, AI Analyzer, Data Masking, Guardrails,
Jira Templates and Runbooks Setup.

### `CodeSnippet`
Scrollable code block with copy-to-clipboard button. `variant` accepts `'black'` (default, terminal look) or `'gray'` (light surface).
```jsx
import CodeSnippet from '@/components/CodeSnippet'

<CodeSnippet code="docker run ..." />
<CodeSnippet code={mcpConfigJson} variant="gray" />
```

### `CodeEditor`
An editable code field: line numbers, YAML colors, undo, and a red underline
on each line a problem names, with the problem on hover. CodeMirror 6 inside;
the page passes text in and gets text out. `value` resets the text when the
page sets a text the editor did not send (after a save or a reload); a late
echo of the editor's own text does not undo newer keys. `problems` is
`[{ line, message }]`, line from 1; a line past the end is dropped. List the
problems in words beside it too: an underline is not the only signal. Used by
the sidecar YAML editor.
```jsx
import CodeEditor from '@/components/CodeEditor'

<CodeEditor label="Configuration" value={text} onChange={setText}
  problems={[{ line: 4, message: 'appdb: upstream is required' }]} minHeight={480} />
```

### Tables: which one

**Every list or table of items is a `Table` or a `List`.** No page builds its
own rows: no `.map` of `Paper`, `Flex`, `Group` or `Box` with borders between
them, no hand-made header row. `Table` is the table of every page. Columns, a
row that opens the item, selection and expandable rows are its variations
(props), not other components. The design-system page shows each one (`npm run design`,
Components, "Tables").

| You show | Use |
| --- | --- |
| Rows of items with columns, or a panel after a row: Resources, Data Masking rules, Agents, sessions, users, facts on a details page | `Table` |
| Plain values inside a `Table` row: an item's facts in its `Table.Panel`, a few numbers in a cell | `SimpleTable` (only inside a `Table`) |
| Rows with no columns: a name, a description and one action (Guardrails) | `List`, its rows `List.Row` |

`SimpleTable` is never a table of its own: outside a `Table` it throws. Some
older pages still use it on its own with `legacyStandalone`; those files are
listed in `test/simpleTable.test.js`, and the list only shrinks. Do not add
one: build the table with `Table`, and when you touch one of those pages, move
it to `Table` and take it off the list.

A `List`'s rows are `List.Row` (in the file, or in a local component it
imports, such as `GuardrailListItem`). `test/listRows.test.js` is a coarse
check: it fails on a file that renders `List` and never names `List.Row`
(the pages that still do are listed there, and that list only shrinks). A
file that mixes `List.Row` with rows of its own passes it, so check that in
review.

### `Table`
The app's table. Rows are items; a cell holds anything: a name with a
description, badges, `Pill`s, an avatar, a `Switch`, buttons, an `ActionMenu`.
Cells line up with the header whatever they hold (a CSS grid with subgrid
rows). A cell goes to its column by `column` key, not by order; a key that is
not in `columns` throws, and so does a `Table.Row`, `Table.Cell` or
`Table.Panel` outside a `Table`. Code: `components/Table/index.jsx`.

```jsx
import Table from '@/components/Table'

const COLUMNS = [
  { key: 'name', label: 'Name', width: 'minmax(0, 2fr)' },
  { key: 'attributes', label: 'Attributes' },               // width defaults to minmax(0, 1fr)
  { key: 'status', label: 'Status', width: 'max-content' },
  { key: 'actions', label: 'Actions', width: 'max-content', align: 'end', labelHidden: true },
]

<Table columns={COLUMNS} aria-label="Resources">
  {resources.map((r) => (
    <Table.Row key={r.id} onClick={() => navigate(`/resources/${r.name}`)}>
      <Table.Cell column="name">
        <Text fw={600} truncate>{r.name}</Text>
        <Text size="xs" c="dimmed" truncate>{r.description}</Text>
      </Table.Cell>
      <Table.Cell column="attributes">{r.tags.map((t) => <Pill key={t}>{t}</Pill>)}</Table.Cell>
      <Table.Cell column="status"><Badge variant="active">Online</Badge></Table.Cell>
      <Table.Cell column="actions">
        <Button variant="secondary" size="sm">Configure</Button>
        <ActionMenu>…</ActionMenu>
      </Table.Cell>
    </Table.Row>
  ))}
</Table>
```

- **Column**: `{ key, label, width, align, labelHidden, control }`. `width` is
  a CSS grid track: `minmax(0, 2fr)` for the name, `max-content` for a badge,
  a switch or the actions. `align: 'end'` for the actions and for numbers.
  `labelHidden` keeps the header label for screen readers only. `control`
  sets the padding of a control column: `'checkbox'` (no end padding, so the
  checkbox sits next to the name) or `'toggle'` (a panel's chevron: `sm` at
  the start, none at the end, as its button has its own hit area). Any other
  value throws.
- **Text**: 14px in a cell and in a panel. A `Text` with no `size` is 14px
  there; give it a `size` only to change that.
- **A row that opens the item**: `Table.Row onClick`. Hover fill
  (`--hoop-surface-muted`), focus ring, Enter and Space. A click on a control
  in the row (a button, a link, a switch, a checkbox, a menu, anything with
  `data-list-stop`) stays the control's, and so does a click in a portal
  opened from the row. A row with no `onClick` has no hover fill.
- **Selection**: a `max-content` checkbox column with `labelHidden` and
  `control: 'checkbox'`, and
  `Table.Row selected`: the row fills one gray step darker
  (`--hoop-surface-strong`); the checkbox carries the indigo and the state
  (a plain table has no row selection for assistive technology, so the row
  gets no `aria-selected`). Bulk actions go in a `Group` above the table.
- **Expandable rows**: `Table.Panel` right after its `Table.Row`, not inside
  it (inside, it throws): a row of its own with one cell, as wide as the
  table, so a click in it never reaches the row. `lgAlt` (24px) padding, for the item's facts (a
  `SimpleTable`), a form or a note. Render it only while open. The toggle is
  an `ActionIcon` in a `control: 'toggle'` column with
  `aria-expanded` and `aria-controls` set to the panel's `id`.
- **No header**: `header={false}`, for facts on a details page (a key and a
  value column) or a sample list.
- **Narrow screens** (below `sm`, 48em): the header goes and each row stacks
  its cells, each under its column label (not the first labelled column's,
  which is the item's name, nor a `labelHidden` one). Nothing scrolls
  sideways.
- **States**: the page draws loading, empty and error around the table
  (`PageLoader`, `EmptyState`), as on any list page.
- **Header**: monospace (JetBrains Mono), uppercase, 12px, faint
  (`--hoop-text-faint`). Write the label in sentence case (`label: 'Resource
  Roles'`): the CSS sets the font and the case.
- **The name cell**: the name `Text fw={600}` (14px), its description
  `Text size="xs" c="dimmed"` (12px). An icon only when it tells the rows
  apart (a resource type, a provider): a round `Avatar` (`size={32}
  color="indigo" variant="light"`: an indigo tint, the icon in solid indigo)
  before them, in a `Group gap="sm"`. The same icon on every row is noise:
  leave it out (Guardrails, Data Masking).

### `SimpleTable`
Plain values in rows and columns, **only inside a `Table`** (a `Table.Panel`
or a `Table.Cell`). Its column header looks like `Table`'s: monospace,
uppercase, 12px, faint, no fill. A row label (`Th` in `Tbody`, a key) stays in sentence case. It is Mantine's table, so it re-exports `Thead`, `Tbody`, `Tr`, `Th`,
`Td` and `Caption`. `scrollable` lets a wide one scroll sideways on a phone.
```jsx
import SimpleTable from '@/components/SimpleTable'
import Table from '@/components/Table'

<Table columns={columns}>
  <Table.Row>{/* the item's cells, with the toggle */}</Table.Row>
  <Table.Panel id={panelId}>
    <SimpleTable>
      <SimpleTable.Thead>
        <SimpleTable.Tr>
          <SimpleTable.Th>Host</SimpleTable.Th>
          <SimpleTable.Th ta="end">Sessions this week</SimpleTable.Th>
        </SimpleTable.Tr>
      </SimpleTable.Thead>
      <SimpleTable.Tbody>
        <SimpleTable.Tr>
          <SimpleTable.Td>pg-prod.internal:5432</SimpleTable.Td>
          <SimpleTable.Td ta="end">1,284</SimpleTable.Td>
        </SimpleTable.Tr>
      </SimpleTable.Tbody>
    </SimpleTable>
  </Table.Panel>
</Table>
```
> The wrapper's CSS already sets the header size and weight on every `th`. Do not wrap the content in `<Text>`.

Its spacing, text size and lines are `Table`'s: a 40px header with 10px × 16px
header cells, 12px × 16px cells, 14px text, a header line in the frame's color
and lighter lines between rows. `verticalSpacing` and `horizontalSpacing` throw:
a call site does not change them.

### `List`
A short block of rows with no columns (a name, a description and one action).
It draws the outer border, the corners and the line between rows from
`--hoop-list-radius` and `--hoop-list-border`; a row draws none of them and
takes no first/last flag. `List.Row` is a padded line whose first `List.Cell`
takes the space; any element works as a row. `List.Row icon={<ShieldCheck
size={16} />}` puts the item's icon in a round indigo tile before the cells,
as in a `Table` name cell. Give one only when the icons tell the rows apart;
the same icon on every row is noise. Text in a
`List.Row` is 14px: the name `Text fw={600}`, the description `Text size="xs"
c="dimmed"`. Below `sm` (48em) a row's action goes to a second line,
under the text, so the name keeps the row's width. More than a name and one action,
selection or a panel: use `Table`.

```jsx
import List from '@/components/List'

<List>
  <List.Row icon={<ShieldCheck size={16} />}>
    <List.Cell><Text fw={600}>Block DROP TABLE</Text><Text size="xs" c="dimmed">Guardrail</Text></List.Cell>
    <List.Cell><Button variant="secondary" size="sm">Configure</Button></List.Cell>
  </List.Row>
</List>

<List component="ul">{items.map((i) => <li key={i.id}>…</li>)}</List>
```

### `DocsBtnCallOut`
Bordered link to external documentation. Equivalent of `webapp.components.callout-link` in CLJS.
```jsx
import DocsBtnCallOut from '@/components/DocsBtnCallOut'

<DocsBtnCallOut href="https://hoop.dev/docs/..." text="Learn more about gRPC" />
```
Props: `href` (string), `text` (string), `size` (`sm` by default; `md` beside a
default-size action, as in `FeatureEmptyState`).

### `SetupDocsHint`
Inline "Learn more about `<topic>` setup in our Docs ↗" line under a setup choice, as the CLJS wizard shows it.
```jsx
import SetupDocsHint from '@/components/SetupDocsHint'

<SetupDocsHint topic="HashiCorp Vault" href={docsUrl.setup.configuration.secretsManager} />
```

### `MethodCard`
Selectable card for picking an installation/deployment method (icon + label + description).
```jsx
import MethodCard from '@/components/MethodCard'

<MethodCard
  icon={Docker}
  label="Docker"
  description="Run the agent as a Docker container"
  selected={installMethod === 'docker'}
  onClick={() => setInstallMethod('docker')}
/>
```

### `ActionCard`
A card that runs one action or opens one page: icon, title, description and a trailing chevron. Use for a list of next steps (the resource wizard's success step, the onboarding). `image` renders a logo `src` in place of `icon`, `badge` a node next to the title, and `disabled` dims it.
```jsx
import ActionCard from '@/components/ActionCard'
import { PackagePlus } from 'lucide-react'

<ActionCard
  icon={PackagePlus}
  title="Add another resource"
  description="Set up a new resource from scratch"
  onClick={() => navigate('/resource-catalog')}
/>
```
Differs from `SelectionCard`: it has no selected state.

### `OnboardingLayout` (`src/layout/OnboardingLayout.jsx`)
The frame of an onboarding page: no sidebar, no header. `logout` adds a "Log out" button top right. Also exports `OnboardingLogo` and `LogoutButton`.

### `SelectionCard`
Selectable card for picking a single option from a group (lucide icon + title + description). Use for mutually exclusive choices like the analytics privacy mode in Settings → Infrastructure.
```jsx
import SelectionCard from '@/components/SelectionCard'
import { BarChart3 } from 'lucide-react'

<SelectionCard
  icon={BarChart3}
  title="Identified"
  description="Share usage data including identified events."
  selected={mode === 'identified'}
  onClick={() => setMode('identified')}
/>
```
Differs from `MethodCard` by accepting a lucide icon component instead of image sources, and rendering the icon in a `ThemeIcon` rather than an `Avatar`. Pass `disabled` when the choice is locked (Hoop-managed access request rules cannot change their access type) — the card dims, stops responding to hover and no longer fires `onClick`, while a selected one keeps its accent fill so it still reads as the current choice.

The icon sits in a square tile. Selected, the card takes a light indigo tint and an indigo border, and the icon tile turns indigo. Two optional props cover richer cards: `image` renders a logo `src` in the icon slot instead of `icon`, and `badge` renders a node next to the title. Both are used by the AI Session Analyzer, whose provider cards carry vendor logos and whose risk-action cards carry a "Recommended" pill.
```jsx
<SelectionCard
  image="/images/anthropic-logo.svg"
  title="Anthropic"
  badge={<Badge variant="active" size="xs">Recommended</Badge>}
  selected={provider === 'anthropic'}
  onClick={() => setProvider('anthropic')}
/>
```

### `RingProgress`
Compact progress ring with a built-in percentage label, sized for inline/sidebar use (e.g. the Config Status checklist). `value` is 0–100. Arc color defaults to `indigo.5` (the Figma main accent), track to `gray.2`.
```jsx
import RingProgress from '@/components/RingProgress'

<RingProgress value={33} />                    // 32px ring, "33%" label
<RingProgress value={80} size={48} label={<Text fz="xs">4/5</Text>} />
```

### `SegmentedControl`
Segmented control with a **locked item** concept for gated options: visible and hoverable, but not selectable.
```jsx
import SegmentedControl from '@/components/SegmentedControl'

<SegmentedControl
  size="xs"
  value={range}
  onChange={setRange}
  lockedTooltip="Available on Enterprise plan only."
  data={[
    { value: '1', label: '24h', locked: isFreeLicense },
    { value: '7', label: '7d' },
  ]}
/>
```
Locked items render dimmed, show `lockedTooltip` on hover, and are dropped in `onChange`. Do **not** reach for Mantine's `disabled` instead: it sets `pointer-events: none`, which kills hover, so the tooltip would never open and the user would see a greyed-out option with no explanation.

### `StepAccordion`
Multi-step accordion that mirrors the CLJS wizard pattern.
```jsx
import StepAccordion from '@/components/StepAccordion'

<StepAccordion
  steps={[
    { id: 'info', title: 'Agent information', subtitle: 'Name your agent', done: created, content: <FormStep /> },
    { id: 'install', title: 'Installation', disabled: !created, content: <InstallStep /> },
  ]}
  activeStep={activeAccordion}
  onChange={setActiveAccordion}
/>
```

### `ProtectedRoute` / `GatewayProtectedRoute`
Route guard — checks auth, fetches user, then `adminOnly`, `role`, `licenseFeature` and `selfhostedOnly`. `GatewayProtectedRoute` adds the agents swap: with `experimental.agents` off, every agent path (`modes/agentPaths.js`) lands on Sidecars or Reviews. Both already wrap every route through the product `Page` (`layout/GatewayPage`). Do not add another instance.

### `Stepper`
Horizontal step indicator for a multi-page flow (numbered circles joined by a rule). Controlled by the zero-based `active` step; render the step body below it yourself.
```jsx
import Stepper from '@/components/Stepper'

<Stepper active={step}>
  <Stepper.Step label="Connect" />
  <Stepper.Step label="Configure" />
  <Stepper.Step label="Overview" />
</Stepper>
```
`StepAccordion` is the vertical, one-page wizard (Agents); `Stepper` is for a flow whose steps replace each other (the sidecar setup).

### SectionRow

Two-column form row: heading and supporting copy on the left (span 2), fields on the
right (span 5), on a `Grid columns={7}`.

```jsx
<Stack gap="xxlAlt">
  <SectionRow title="Identity" description="What this section is for.">
    <Stack gap="md">{fields}</Stack>
  </SectionRow>
</Stack>
```

`titleFw` sets the heading weight (default 500); the sidecar AI Analyzer form uses 600,
as its design does.

**This is the app's form layout.** Sixteen form pages put their fields straight on the
page background — none wraps inputs in a bordered container, `Paper withBorder` is for
lists and tables — and ten lay them out on this grid. Moving the explanation into the
left column is what lets each field drop its own `description`, which is most of what
makes a long form read as a wall of grey.

It was copied by hand into ten pages before it was a component, and those copies are
still there; `pages/Features/AiSessionAnalyzer/components/SectionRow` re-exports this
one. Collapsing the rest is a mechanical change of its own.

### FormFooter

Action bar pinned to the bottom of the viewport, for a form long enough that its Save
would scroll out of reach. `left` is the secondary action, `children` the primary ones.
The caller pads its own content by the exported `FORM_FOOTER_CLEARANCE`.

```jsx
<FormFooter left={<Button variant="secondary" onClick={back}>Back</Button>}>
  <Button onClick={save} loading={saving}>Save</Button>
</FormFooter>
```

Fixed, not `sticky; bottom: 0` — the body is the scroll container, so sticky only pins
while the parent runs past the fold and a short form would leave the bar mid-page. The
left edge reads `var(--app-shell-navbar-offset)`, which Mantine publishes on the AppShell
root and its own `AppShell.Header` uses under `layout="alt"`; that is why the bar follows
the sidebar collapsing instead of recomputing its width from a store.

### `ClojureApp`
Bridge component that mounts the CLJS bundle for un-migrated routes. Mounted only by `modes/gateway.jsx` (the `/`, `/onboarding/*` and `/*` leaves). Do not use elsewhere.

### `NotImplemented`
A route that exists in the information architecture but has no backend yet. Names the project that owes the work and lists what is missing; renders nothing that looks like loaded data.
```jsx
<NotImplemented title="Reviews" project="Reviews (Human in the Loop)" missing={['Approve and reject']} />
```

### Route wrappers (`src/modes/gateway.jsx`)
`Page`, `Guard`, `Home`, `Onboarding`, `CatchAll`. Read by `Router.jsx` only — see `CLAUDE.md`, "Routing, gates and roles".

### `POST_LOGIN_PATH` / `POST_SETUP_PATH` (`src/modes/`)
Where an auth page sends the user next: `/client` after login, `/onboarding` after a local org's first sign-up.

### `useRuleTraffics` (`src/modes/`)
Answers which traffic a guardrail, masking or analyzer rule can protect: always `['agent', 'sidecar']`.

### `ByRuleTraffic` (`src/modes/`)
`<ByRuleTraffic kind={RULE_KIND_ANALYZER} fetchRule={aiSessionAnalyzerService.getRule} listPath="/features/ai-session-analyzer" agent={<GatewayAiAnalyzerForm />} sidecar={<SidecarAiAnalyzerForm />} />` — picks the analyzer rule form. With both traffics, an edit reads the rule and a new rule takes `?traffic=sidecar`. A rule with both vocabularies gets an empty state that links back to `listPath`. Guardrails and masking have one form each and do not use it. Used in `Router.jsx` only.

### `RuleTrafficBadge` / `NewRuleButton`
`<RuleTrafficBadge traffic="sidecar" />` marks a rule as agent, sidecar or both. `<NewRuleButton traffics={traffics} onCreate={(traffic) => …} blocked={{ agent: 'Needs a DLP provider' }}>Create</NewRuleButton>` is a button with one traffic and a menu with two (analyzer page only).

### `RuleSupportTag`
`<RuleSupportTag side="sidecar" />` / `side="agent"` — inline "Sidecar only" / "Agent only" marker for a form option that one engine does not run. Put it in an input `label` (`<Group gap="xs">Label <RuleSupportTag side="sidecar" /></Group>`) or in a `Select` `renderOption`. The reasons live in `utils/ruleSupport.js` (`guardrailAgentBlockers`, `maskingAgentBlockers`).

### `Input` (theme-level, no wrapper)
Global resting border color **and height scale** for every Input-based component (`TextInput`, `Select`, `Textarea`, `MultiSelect`, `DatePickerInput`, …) via `Input.extend()` in `src/components/Input/theme.js` (registered in `src/theme.js`). Fields default to `size="md"` = 40px with xs=24 / sm=32 / lg=48 variants — see "Control size scale" above. The border is `--input-bd`, which Mantine declares per variant directly on the input wrapper element — a `:root` override from `cssVariablesResolver` never reaches it, so the extension applies a co-located CSS Module rule on the wrapper instead. Scoped to `[data-variant='default']:not([data-error])` so filled/unstyled variants, the error state, and the focus swap keep Mantine's behavior. To change the app-wide input border, edit `src/components/Input/Input.module.css` — do not add border variables to `cssVariablesResolver`.

### `Paper` (theme-level, no wrapper)
Global border color for `Paper` — and `Card`, which renders through Paper — via `Paper.extend()` in `src/components/Paper/theme.js` (registered in `src/theme.js`). Same story as `Input`: Mantine declares `--paper-border-color` per color scheme directly on the Paper root, out of reach of `cssVariablesResolver`, so a co-located CSS Module rule overrides it on the element. Only visible on instances using `withBorder`; the value matches the app-wide input resting border. To change it, edit `src/components/Paper/Paper.module.css`.


Surfaces by role, set in `Paper.module.css` from the theme tokens. Pick a
`variant` instead of a color:

| `variant` | Use | Border with `withBorder` |
|-----------|-----|---------------|
| `subtle` | a card in a page or modal (insight cards) | soft |
| `outline` | a framed viewer (live tail, RDP player) | soft |
| `muted` | a gray strip, a "preview not available" card | — |
| `strong` | a chip or a notice on a subtle surface | — |
| `accent`, `accent-strong` | AI features (Figma "AI Data Masking") | — |
| `info`, `warning` | a tinted note (`Callout`) | — |

```jsx
<Paper withBorder variant="subtle" radius="md" p="sm">…</Paper>
```

### `Code` variants
`components/Code/theme.js`: `variant="accent"` marks an identifier such as an
event name (`accent-outline` adds a border); `variant="terminal"` is a dark
payload block (`<Code block variant="terminal">`).

### `Divider` (theme-level, no wrapper)
`components/Divider/theme.js` gives every `Divider` the soft border color
(Mantine's default is `gray-3`, too dark in this theme). A `color` prop still
overrides it.
### `Pill` (theme-level, no wrapper)
Chips are styled globally via `Pill.extend()` in `src/components/Pill/theme.js` (registered in `src/theme.js`): fully rounded, Figma neutral background `rgba(0,0,51,0.06)`, `#60646c` text. Every Mantine component that renders pills — `MultiSelect`, `TagsInput`, `PillsInput` compositions — inherits it automatically, matching the legacy webapp's react-select chips. The managed protection-profile pill is `variant="managed"` (indigo), set in the same theme: its styles are inline, so a page class cannot override them.

### `Badge`
Semantic status badge. Use the `variant` shorthand to express meaning; falls back to standard Mantine props otherwise. Every badge is a pill (`--hoop-badge-radius`, set in `components/Badge/theme.js`); a `radius` prop does nothing. A status badge is 11px on a 20px pill; filled and outline badges use step 7 of their color and a light badge writes its text in step 9, so every badge reads at 4.5:1 or more.
```jsx
import Badge from '@/components/Badge'

<Badge variant="active">Active</Badge>       // green.7 filled
<Badge variant="inactive">Deactivated</Badge> // gray.7 outline
<Badge variant="warning">Reviewing</Badge>   // amber light, amber.9 text
<Badge variant="danger">Failed</Badge>       // red.7 filled
// Standard Mantine props also work:
<Badge color="indigo" variant="outline">Custom</Badge>
// The dot form (Figma "Badge" with `_Dot`): one neutral pill, the state as a
// coloured dot before the word. The control plane's sidecar status uses it.
<Badge variant="active" dot>Active</Badge>
```

### `Avatar`
Round tile for an icon, an image or a short label, and `Avatar.Group` to overlap several (Figma "Avatar Group": 24px circles, 8px overlap, a 1px ring in the body colour). Used for the listeners and the policies of a sidecar row.
```jsx
import Avatar from '@/components/Avatar'

<Avatar.Group>
  <Avatar size={24} color="pink" variant="light"><Sparkles size={14} /></Avatar>
  <Avatar size={24} color="gray" variant="light">+2</Avatar>
</Avatar.Group>
```
`radius` defaults to `xl`; `tile` makes it a square icon tile (`--hoop-icon-radius`), so a page never passes a radius; `Avatar.Group` overlaps by 6px unless `spacing` says otherwise. Wrap an avatar in `Tooltip` for its label, since a 24px circle carries none.

### `ActionMenu`
Dropdown action menu for table rows and cards. Uses a `MoreHorizontal` icon trigger.
```jsx
import ActionMenu from '@/components/ActionMenu'

<ActionMenu>
  <ActionMenu.Item onClick={() => navigate('/configure')}>Configure</ActionMenu.Item>
  <ActionMenu.Divider />
  <ActionMenu.Item danger onClick={handleDelete}>Delete</ActionMenu.Item>
</ActionMenu>
```
Props on `ActionMenu.Item`: `onClick`, `disabled`, `danger` (red color). Everything else
(`leftSection`, `id`, ...) is forwarded to Mantine's `Menu.Item`.

Props on `ActionMenu`: `target` (replaces the default kebab trigger — must forward a ref),
`width` (default 180), `position` (default `bottom-end`), `disabled`. `ActionMenu.Label`
and `ActionMenu.Divider` are re-exported. The header's user menu is the `target` use case.

> No `Drawer` wrapper exists, deliberately. The two drawers in the app (the mobile sidebar
> in `layout/Layout.jsx` and the Native Connections drawer) want opposite geometry on every
> axis, so a shared wrapper would be a pass-through with two mutually exclusive prop
> bundles. Revisit if a third drawer appears.

### `Modal`
Application modal dialog wrapping Mantine `Modal` with centered + radius defaults. Every Mantine modal dims the page at 40%, as the CLJS dialogs do (`components/Modal/theme.js`).
```jsx
import Modal from '@/components/Modal'
import { useDisclosure } from '@mantine/hooks'

const [opened, { open, close }] = useDisclosure(false)
<Modal opened={opened} onClose={close} title="Add User" size="lg">
  {/* form content */}
</Modal>
```

### `ConfirmDialog`
Confirmation for a destructive or irreversible action: title, body, Cancel and a confirm button. `danger` paints the confirm red; `loading` keeps it open (Cancel, Escape, outside click, close button).
```jsx
import ConfirmDialog from '@/components/ConfirmDialog'

<ConfirmDialog opened={opened} title="Delete role?" confirmLabel="Confirm and delete" danger
  loading={deleting} onConfirm={handleDelete} onClose={close}>
  <Text size="sm">This cannot be undone.</Text>
</ConfirmDialog>
```

### `TestConnectionModal`
The "Connectivity Check" modal: agent status and connection status, each updating on its own. Presentational; the caller runs the two probes (`GET /connections/:name`, `GET /connections/:name/test`). Used by Configure Role and `/resources`.
```jsx
import TestConnectionModal from '@/components/TestConnectionModal'

<TestConnectionModal opened={test.opened} testing={test.testing} connectionName={test.connectionName}
  agentStatus={test.agentStatus} connectionStatus={test.connectionStatus}
  durationMs={test.durationMs} errorMessage={test.errorMessage} onClose={closeTest} />
```
`agentStatus`: `checking | online | offline`. `connectionStatus`: `checking | successful | failed`.

### `Select`
Single-value select input.
```jsx
import Select from '@/components/Select'

<Select
  label="Status"
  data={[{ value: 'active', label: 'Active' }, { value: 'inactive', label: 'Inactive' }]}
  value={status}
  onChange={setStatus}
/>
```

### `MultiSelect`
Multi-value select input, commonly used for groups and connection lists.
```jsx
import MultiSelect from '@/components/MultiSelect'

<MultiSelect
  label="Groups"
  data={groupOptions}
  value={selectedGroups}
  onChange={setSelectedGroups}
  searchable
  clearable
/>
```

### `Radio`
Radio input. Re-exports `Radio.Group` and `Radio.Indicator` so call sites never import from Mantine directly. `Radio.Indicator` renders the radio visual without an `<input>` — use it inside buttons/cards (e.g. selectable option cards) where a nested input would be invalid markup.
```jsx
import Radio from '@/components/Radio'

<Radio.Group value={value} onChange={setValue} label="Mode">
  <Radio value="a" label="Option A" />
  <Radio value="b" label="Option B" />
</Radio.Group>

// Inside a selectable card (no real input):
<UnstyledButton role="radio" aria-checked={selected} onClick={onSelect}>
  <Radio.Indicator checked={selected} size="sm" />
</UnstyledButton>
```

### `Switch`
Toggle switch for boolean settings.
```jsx
import Switch from '@/components/Switch'

<Switch label="Enable integration" checked={enabled} onChange={(e) => setEnabled(e.currentTarget.checked)} />
```

### `Checkbox`
Checkbox for opt-in lists and selections. Square, from `--hoop-field-radius`; a `radius` prop does nothing. `label` and `description` render beside the box. `Checkbox.Card`, `.Group` and `.Indicator` are re-exported.
```jsx
import Checkbox from '@/components/Checkbox'

<Checkbox label="Select all" checked={all} indeterminate={some && !all} onChange={toggleAll} />
```

### `TextInput`
Standard text input field.
```jsx
import TextInput from '@/components/TextInput'

<TextInput label="Name" placeholder="e.g. my-key" value={name} onChange={(e) => setName(e.currentTarget.value)} />
```

### `SourcedInput`
Input paired with an optional credential source picker (Manual / Vault KV / AWS Secrets Manager / AWS IAM Role) glued to its left. The picker carries the seam border so the two components meet at a single shared edge and read as one control. When `sources` is empty or has a single entry, only the input renders.
```jsx
import SourcedInput from '@/components/SourcedInput'

<SourcedInput
  label="Host"
  required
  type="password"
  value={value}
  onChange={setValue}
  source={source}
  sources={['manual-input', 'aws-secrets-manager']}
  onSourceChange={setSource}
/>

// Sizes follow the app control scale — default `md` (40px), sm/lg variants:
<SourcedInput size="sm" {...props} />
```
Supports `type="text" | "password" | "textarea"` and `size="sm" | "md" | "lg"` (default `md`, the app-wide control default). Heights track the `--hoop-control-height-*` variables so a SourcedInput lines up with a TextInput of the same size on the same form. Textareas render the picker stacked above instead of inline — multi-line + horizontal picker doesn't read cleanly.
`tooltip` adds a help icon next to the label that shows the text on hover (the resource setup wizard passes the catalog field description).
The picker keeps the width of its longest option, so inputs line up. The label reads `--input-label-size` and its gap `--input-label-gap`, so a page that resizes Mantine labels resizes these too.

### `PasswordInput`
Password / secret input with visibility toggle.
```jsx
import PasswordInput from '@/components/PasswordInput'

<PasswordInput label="API Token" value={token} onChange={(e) => setToken(e.currentTarget.value)} />
// Read-only (for generated passwords):
<PasswordInput value={password} readOnly />
```

### `Pagination`
Page-based pagination control.
```jsx
import Pagination from '@/components/Pagination'

<Pagination total={totalPages} value={page} onChange={setPage} />
```

### `Accordion`
Expandable accordion. Re-exports sub-components so call sites never import from Mantine. Its corners come from `--hoop-card-radius` (`components/Accordion/theme.js`); a `radius` prop does nothing.
```jsx
import Accordion from '@/components/Accordion'

<Accordion>
  <Accordion.Item value="details">
    <Accordion.Control>Show details</Accordion.Control>
    <Accordion.Panel>Expanded content here</Accordion.Panel>
  </Accordion.Item>
</Accordion>
```

### `CopyButton`
Icon button that copies `value` to the clipboard. Shows a checkmark for 2 seconds after copying.
```jsx
import CopyButton from '@/components/CopyButton'

<CopyButton value="secret-key-here" />
<CopyButton value={key} label="Copy API Key" />
// Inside an input rightSection (~38px slot), use the small variant:
<TextInput rightSection={<CopyButton value={key} size="sm" />} />
```

### `DatePickerInput`
Date or date range picker. Requires `@mantine/dates` (already installed). Styles imported in `main.jsx`.
```jsx
import DatePickerInput from '@/components/DatePickerInput'

// Single date:
<DatePickerInput label="Start date" value={date} onChange={setDate} />
// Date range:
<DatePickerInput type="range" label="Period" value={[start, end]} onChange={setRange} w={220} />
```

### `Callout`
A tinted note with an icon, an optional action on the right. `tone`: `neutral` (default), `info` or `warning`.

```jsx
import Callout from '@/components/Callout'

<Callout icon={TriangleAlert} tone="warning" action={<Button size="xs">Try again</Button>}>
  <Text size="sm">Could not load the sidecars.</Text>
</Callout>
```

### `FreeLicenseCallout`
In-page callout for free-license users on Enterprise-gated feature pages. React equivalent of `webapp.shared-ui.free-license-banner` from the CLJS app. The callout's "Contact our Sales team" link opens Intercom when analytics tracking is enabled, otherwise opens `https://hoop.dev/meet` in a new tab.
```jsx
import FreeLicenseCallout from '@/components/FreeLicenseCallout'
import { useUserStore } from '@/stores/useUserStore'

const isFreeLicense = useUserStore((s) => s.isFreeLicense)

{isFreeLicense && (
  <FreeLicenseCallout message="Applying rulepacks to connections is an Enterprise feature." />
)}

// Hard limit reached — red variant
<FreeLicenseCallout variant="limit" message="You reached the free-plan limit." />
```
Props: `message` (string), `variant` (`'info'` | `'limit'`, default `'info'`). Always gate the render on `useUserStore.isFreeLicense` at the call site so it disappears for Enterprise users.

### `EnterpriseBanner`
Dark-navy enterprise upsell banner pinned to feature pages for free-plan users (activation journey). React counterpart of the CLJS `webapp.features.activation-journey.views.enterprise-banner`, sharing the same visual (`--brand-navy`, the brand's dark navy). The built-in "Talk to Sales" button opens Intercom when analytics tracking is enabled (booting it first if needed, via `useUserStore.showIntercomMessage`), otherwise `https://hoop.dev/meet` in a new tab.
```jsx
import EnterpriseBanner from '@/components/EnterpriseBanner'
import { useUserStore } from '@/stores/useUserStore'

const isFreeLicense = useUserStore((s) => s.isFreeLicense)

{isFreeLicense && <EnterpriseBanner />}

// Custom copy
<EnterpriseBanner title="Protect your resource" subtitle="..." badgeLabel="Enterprise" />
```
Props (all optional): `title` (default `"Unlock all protection controls"`), `subtitle` (default `"Unlock unlimited Guardrails, Masking Rules, AI Analyzer, and more."`), `badgeLabel` (default `"Enterprise"`), `primary` and `secondary` (`{ label, onClick }`; `primary` replaces Talk to Sales), `flat` (square corners, for a banner glued to another surface). Always gate the render on `useUserStore.isFreeLicense` at the call site. Use `FreeLicenseCallout` for inline informational/limit callouts; use this for the pinned dark upsell surface.

### `DarkScope`
Draws its children in the dark scheme while the app stays light: the runbooks runner's theme toggle (CLJS `.dark` on the runner). Values come from `DARK_TOKENS` and Mantine's dark scheme (`darkScopeVariables` in `theme.js`). A portal (Modal, Select dropdown) renders outside the scope and stays light.
```jsx
import DarkScope from '@/components/DarkScope'

<DarkScope dark={dark} h="100%" className={classes.runner}>…</DarkScope>
```
Props: `dark` (off renders a plain Box), plus any Box prop.

### `ValueFilter`
Popover-backed single-value filter dropdown — icon trigger, search input, and a scrollable list. Used for filtering tables by a single column value (resource, type, attribute, tag, …).
```jsx
import ValueFilter from '@/components/ValueFilter'
import { Rotate3d } from 'lucide-react'

<ValueFilter
  icon={Rotate3d}
  label="Resource"
  values={resourceOptions}
  selected={filters.resource}
  onSelect={(v) => setFilter('resource', v)}
  onClear={() => setFilter('resource', null)}
/>
```
Props: `icon` (lucide component), `label` (string), `values` (string[]), `selected` (string | null), `onSelect(value)`, `onClear()`.
### `Autocomplete`
Single-value combobox: free-typing input with autocompleted suggestions. Differs from `Select` in that the user can type any value (not just the ones in `data`).
```jsx
import Autocomplete from '@/components/Autocomplete'

<Autocomplete
  label="Key"
  data={['team', 'environment', 'region']}
  value={value}
  onChange={setValue}
/>
```

### `TagsEditor`
Controlled key/value tags editor: one Key/Value `Autocomplete` pair per tag plus an Add row. Suggestions come from `pool` (`[{ key, value }]`); custom keys and values are accepted. `hoop.dev/<category>.` keys show their short label (`labelForTag` in `utils/tags.js`). Used by Roles → Configure (connection tags) and Agents (agent tags).
```jsx
import TagsEditor from '@/components/TagsEditor'

<TagsEditor value={tags} onChange={setTags} pool={tagsPool} disabled={saved} />
```
`onChange` receives the whole next tags object. `disabled` makes the rows read-only and hides the Add row.
`rules` sets what it accepts: `{ keyPattern, keyError, valuePattern?, valueError?, maxTags?, warnPendingDraft? }`. The default is the Roles → Configure set (key letters, numbers and hyphens). Agents pass `AGENT_TAG_RULES` from `utils/tags.js`, which follows the gateway rules in `gateway/api/validation/tags.go`.

### `NumberInput`
Numeric input. Supports `min`, `max`, `step`, and clamping.
```jsx
import NumberInput from '@/components/NumberInput'

<NumberInput label="Approvals" min={1} value={n} onChange={setN} />
```

### `TagsInput`
Multi-tag creatable input. Each tag becomes a chip; press Enter (or any `splitChars`) to commit. Mantine splits on `,` and drops repeated tags by default; command arguments turn both off.
```jsx
import TagsInput from '@/components/TagsInput'

<TagsInput
  label="Command Arguments"
  value={args}
  onChange={setArgs}
  splitChars={[]}
  allowDuplicates
/>
```


---

### `DateRangeFilter`
The `ValueFilter` trigger for a date range: it opens a range calendar and shows the picked days (`DD/MM/YYYY - DD/MM/YYYY`, `…` for a missing bound). Open, it traps focus and starts with a "Clear filter" button when a value is set. `value` is `[start, end]` as `YYYY-MM-DD` or null; `onChange` gets a complete range only, the first click is held until the second.

```jsx
import { useState } from 'react'
import { Calendar } from 'lucide-react'
import DateRangeFilter from '@/components/DateRangeFilter'

const [range, setRange] = useState([null, null])

<DateRangeFilter icon={Calendar} label="Period" value={range} onChange={setRange} onClear={() => setRange([null, null])} />
```

---

### `AsyncValueFilter`
Async counterpart of `ValueFilter` for **paginated, server-searched** option sources (e.g. orgs with thousands of connections). Same trigger/skeleton, but the option list is fed page-by-page and infinite-scrolls (Mantine `useIntersection` sentinel). Presentational/controlled — pair it with a data hook like `usePaginatedConnections`. `onSelect` receives the full option object. An option may carry an optional `iconUrl`, rendered as a 16px image before its label — that is how the Resource Role filter shows connection-type icons.
```jsx
import AsyncValueFilter from '@/components/AsyncValueFilter'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { Rotate3d } from 'lucide-react'

const roles = usePaginatedConnections({ pageSize: 50 })

<AsyncValueFilter
  icon={Rotate3d}
  label="Resource Role"
  placeholder="Search resource roles"
  selected={selectedRole}
  onSelect={setSelectedRole}
  onClear={() => setSelectedRole(null)}
  options={roles.options}
  loading={roles.loading}
  hasMore={roles.hasMore}
  onLoadMore={roles.loadMore}
  searchValue={roles.searchValue}
  onSearchChange={roles.setSearch}
  onOpen={roles.ensureLoaded}
/>
```
Props: `icon`, `label`, `placeholder`, `selected` (option | null), `onSelect(option)`, `onClear()`, `options` (`[{value,label,iconUrl?}]`), `loading`, `hasMore`, `onLoadMore()`, `searchValue`, `onSearchChange(term)`, `onOpen()`.

---

### `PaginatedMultiSelect`
Generic multi-select for a **paginated, server-searched** option source — built on Mantine `Combobox`/`PillsInput` with infinite scroll (`useIntersection`). Presentational/controlled (no fetching). `selectedOptions` supplies labels for already-selected values so chips render correctly even when the selection is not on the current page. For connections, use the `ConnectionsMultiSelect` wrapper below rather than wiring this directly.
Props: `label`, `description`, `error`, `placeholder`, `required`, `disabled`, `value` (ids[]), `onChange(ids)`, `options`, `selectedOptions`, `loading`, `hasMore`, `onLoadMore()`, `searchValue`, `onSearchChange(term)`, `onDropdownOpen()`.

---

### `PaginatedSelect`
Single-value sibling of `PaginatedMultiSelect`: a select over a **paginated, server-searched** option source, with the search box in the dropdown and infinite scroll. Controlled (no fetching). `onChange` receives the whole option; `selectedLabel` names a value that is not on the loaded pages. The CMDB fields of the Jira prompt gate use it.
```jsx
import PaginatedSelect from '@/components/PaginatedSelect'

<PaginatedSelect
  label="Database server"
  required
  value={pick?.value ?? null}
  selectedLabel={pick?.label ?? null}
  onChange={(option) => setPick(option)}
  options={rows.map((r) => ({ value: r.id, label: r.name }))}
  loading={loading}
  hasMore={hasMore}
  onLoadMore={loadMore}
  searchValue={search}
  onSearchChange={setSearch}
/>
```
Props: `label`, `placeholder`, `searchPlaceholder`, `nothingFound`, `required`, `error`, `disabled`, `value`, `selectedLabel`, `onChange(option)`, `options` (`[{value,label}]`), `loading`, `hasMore`, `onLoadMore()`, `searchValue`, `onSearchChange(term)`, `onDropdownOpen()`, `comboboxProps`.

---

### `ConnectionsMultiSelect`
Resource-role (connection) multi-select with infinite-scroll pagination + server search. Composes `usePaginatedConnections` + `PaginatedMultiSelect` and resolves labels for already-selected ids on demand via `?connection_ids=` (so edit-mode chips show names without loading every connection). This is the React port of CLJS `connections-select` — use it anywhere a feature needs a connection picker.
```jsx
import ConnectionsMultiSelect from '@/components/ConnectionsMultiSelect'

<ConnectionsMultiSelect
  value={form.connectionIds}
  onChange={(ids) => setField({ connectionIds: ids })}
/>
```
Props: `value` (ids[]), `onChange(ids)`, `label` (default "Resource Roles"), `description`, `error`, `placeholder`, `required`, `disabled`.

---

### `ConnectionNamesMultiSelect`
Name-keyed twin of `ConnectionsMultiSelect`, for APIs whose payload carries `connection_names` instead of `connection_ids` (AI Session Analyzer rules, for one). Same composition (`usePaginatedConnections` + `PaginatedMultiSelect`) minus the label resolution — the value *is* the label, so chips render correctly even for connections outside the loaded pages. Pick the wrapper that matches what the endpoint stores; never translate ids to names at the call site.
```jsx
import ConnectionNamesMultiSelect from '@/components/ConnectionNamesMultiSelect'

<ConnectionNamesMultiSelect
  value={form.connectionNames}
  onChange={(names) => setField({ connectionNames: names })}
/>
```
Props: `value` (names[]), `onChange(names)`, `label` (default "Resource Roles"), `placeholder`, `required`, `disabled`.

---

### `SidecarTargetPicker`
Picks the sidecar listeners a rule is distributed to — the control plane's answer to "configure once, enforce across the fleet". Options are grouped by sidecar, with an **All listeners** row that targets the whole sidecar (the configuration's top-level block, which every lane inherits) above its individual lanes. Reads the fleet from `useSidecarStore`.

Used by the sidecar variants of the Guardrails, Data Masking and AI Session Analyzer rule editors (`Sidecar*Fields`).
```jsx
import SidecarTargetPicker from '@/components/SidecarTargetPicker'

<SidecarTargetPicker
  value={form.sidecarTargets}          // [{ sidecar_id, listener_name }]
  onChange={(targets) => setField({ sidecarTargets: targets })}
/>
```
Props: `value` (targets[]), `onChange(targets)`, `label`, `description`, `listenerBlocked(sidecar, listener)` (returns a reason to disable that listener, or null; keep it a stable reference). A listener with no name is left out of the list: the name is the only handle the control plane has on a lane, and a binding to a nameless one is refused on save.

**The payload distinction that matters:** an *absent* `sidecar_targets` leaves a rule's bindings alone; `[]` unbinds it from every sidecar. The three `formToPayload` helpers omit the key entirely where the picker did not render, so a gateway save cannot silently unbind a fleet.

---

### `SidecarListenerFilter`
The filter bar of the control plane's rule lists (Guardrails, Data Masking, AI Analyzer), in place of the gateway's Resource Role and Attribute filters. A sidecar row selects every listener of that sidecar; a listener row selects that one. Same trigger as `ValueFilter`. Loads the fleet from `useSidecarStore` on mount, and shows the loader or the error instead of the tree while that read is pending or failed, or when a sidecar reports `bound_rules_unavailable` (the gateway could not read the bindings, so every rule would read as unbound). A selection made before such a failure is cleared through `onClear`.

The rule list answers carry no targets, but `GET /sidecars` carries every binding (`bound_rules`), so the page matches its rules with `boundRuleNames` from `pages/Sidecars/config.js`. The kind is the API's: `guardrail`, `datamasking` or `analyzer`.
```jsx
import SidecarListenerFilter from '@/components/SidecarListenerFilter'
import { boundRuleNames } from '@/pages/Sidecars/config'

const sidecars = useSidecarStore((s) => s.sidecars)
const [target, setTarget] = useState(null) // { sidecarId, listenerName } | null
const names = target && boundRuleNames(sidecars, target, 'guardrail') // a Set of rule names
const shown = names ? rules.filter((r) => names.has(r.name)) : rules

<SidecarListenerFilter selected={target} onSelect={setTarget} onClear={() => setTarget(null)} />
```
Rendered by the Guardrails, Data Masking and AI Session Analyzer rule lists.

---

### `FeaturePromotion`
Split-screen promotion panel (marketing copy + feature highlights left, illustration right) for a gated feature (`mode="upgrade-plan"`, the Upgrade Plan page). An empty feature uses `FeatureEmptyState` instead. Wrap it in `FullBleed` to fill the screen.
```jsx
import FeaturePromotion from '@/components/FeaturePromotion'
import { FolderLock } from 'lucide-react'

<FeaturePromotion
  featureName="Live Data Masking"
  mode="empty-state"
  image="data-masking-promotion.png"
  description="Zero-config DLP policies…"
  featureItems={[{ icon: <FolderLock size={20} />, title: '…', description: '…' }]}
  onPrimaryClick={goCreate}
  primaryText="Configure Live Data Masking"
  // OR the docs/deprecation path:
  // docsHref={docsUrl.features.aiDatamasking} docsText="Go to docs" extraInformation="…"
/>
```
Props: `featureName`, `title` (replaces "Get more with <featureName>"), `mode` ('empty-state' | 'upgrade-plan'), `image` (file under `/images/illustrations/`), `imageSrc` (a full path instead of `image`), `imagePosition` ('center' | 'left': the edge a cropped image keeps), `tinted` (default true; false drops the illustration background), `description`, `featureItems` (`[{icon, title, description}]`), `onPrimaryClick`, `primaryText`, `extraInformation`, `docsHref`, `docsText`.

---

### `RuleTableControls`
Toolbar under an editable rule table: New / Select / Select all / Delete. Port of the CLJS `rule_buttons`, shared by Jira Templates and Guardrails. Pair it with `makeRowOps` (see Utils below) — `ops.allSelected`, `ops.toggleAll`, `ops.deleteSelected` and `ops.addRow` map 1:1 onto its props. On the free plan pass `disableNew` so a second rule can't be added; selection and deletion stay available (the button is disabled, never hidden).
```jsx
import RuleTableControls from '@/components/RuleTableControls'

<RuleTableControls
  onAdd={() => ops.addRow()}
  selectMode={selectMode}
  onToggleSelectMode={() => setSelectMode((v) => !v)}
  allSelected={ops.allSelected}
  onToggleAll={ops.toggleAll}
  onDelete={ops.deleteSelected}
  disableNew={freeLicense && rows.length >= 1}
/>
```
Props: `onAdd()`, `selectMode`, `onToggleSelectMode()`, `allSelected`, `onToggleAll()`, `onDelete()`, `disableNew`.

---

### `FullBleed` (`src/layout/FullBleed/`)
Lets a page render edge-to-edge and exactly one viewport tall **inside** the padded `PageLayout` — cancels the page padding (single-sourced from `PageLayout`'s `PAGE_PADDING`) and fills the `AppShell.Main` height. Use for hero/promotion panels.
```jsx
import FullBleed from '@/layout/FullBleed'

<FullBleed><FeaturePromotion … /></FullBleed>
```

---

## Page Patterns

### Configure Role page (`pages/Roles/Configure/`)
Reference implementation for a **multi-tab edit page with write-only secrets and a sticky footer**:
- `index.jsx` orchestrates four `Tabs.Panel`s with `keepMounted` so HTML5 form validation can see required inputs even when the user is on a different tab.
- `store.js` keeps `drafts` (editable scalars/arrays) and `stagedSecrets` (Replace/Delete/New on individual credentials) separate, plus a `baseline` snapshot for diffing. `save()` PATCHes only keys that actually diverged.
- `FormFooter.jsx` is sticky via `position: sticky; bottom: 0` in a small CSS Module — the only sanctioned use of CSS Modules in this page because Mantine props can't express a directional border.
- `SecretField.jsx` implements the write-only credential UX with states `set` / `editing` / `deleted` / `new`. Always uses `SecretField` instead of a raw `PasswordInput` for any credential field — the current value is never re-displayed.
- `PredefinedFieldsCredentials.jsx` is the shared renderer driven by a static `{ key, label, required, placeholder, type }[]` schema (`utils/credentialsSchema.js`). Every fixed-schema connection type (catalog DBs, SSH, HTTP proxy, Claude Code, Kubernetes token) reuses it.
- `CustomCredentials.jsx` handles the free-form `custom` type: list existing envvars + an "Add new variable" row that stages keys with `action: 'new'`.

When migrating a similar edit page, prefer extending this pattern over rolling a new state shape.

> **The credential renderers read `useCredentialsStore`**
> (`sections/credentials/store.js`), not `useConfigureRoleStore`. With no
> provider it is the Configure Role store. The resource setup wizard wraps each
> role in `CredentialsStoreProvider` with a store of its own
> (`pages/Resources/Setup/roleCredentials.js`); `createMode: true` there makes
> `PredefinedFields` render every field as a new, masked input. The secret
> actions both stores share are `utils/credentialsSlice.js`.

### `AttributesSelect`
Role attributes picker (Configure Role, resource setup wizard). Hoop-managed
protection-profile attributes (`managed: true`) render as indigo award pills,
removable and re-addable like any other; user attributes as plain pills.
`onCreate(name)` adds a "Create" option for a search that matches nothing.
```jsx
import AttributesSelect from '@/components/AttributesSelect'

<AttributesSelect options={options} value={selected} onChange={setSelected} onCreate={createAttribute} />
```
Not built on `MultiSelect` (it cannot render one pill differently) nor on
`PaginatedMultiSelect` (its contract is server search and paging).

### Settings `SectionRow`
Settings pages use a 2-column grid (description left, control right) via an inline `SectionRow` component defined per-page. Each settings page defines its own since it's not used outside that domain.

```jsx
function SectionRow({ title, description, callout, children }) {
  return (
    <Grid columns={7} gutter="xl">
      <Grid.Col span={2}>
        <Stack gap="xs">
          <Title order={4}>{title}</Title>
          <Text size="sm" c="dimmed">{description}</Text>
          {callout}  {/* optional DocsBtnCallOut */}
        </Stack>
      </Grid.Col>
      <Grid.Col span={5}>{children}</Grid.Col>
    </Grid>
  )
}
```

Reference: `pages/Settings/Infrastructure/index.jsx`.

---

## Hooks (`src/hooks/`)

### `useRuleTrafficFilter(kind)`
The Traffic filter of the guardrail, masking and analyzer lists: `filterProps` for a `ValueFilter`, `matches(rule)`, `trafficOf(rule)` for the badge, and `showAgentFilters` / `showSidecarFilter`. `classifiable` is false where the list response carries no `sidecar_spec` (guardrails today).

### `useLiveEvent(type, handler, enabled = true)`
Calls `handler({ type, id })` for each live event of `type` from the gateway (`GET /events/stream`) while mounted. One connection per browser: the tab holding the `hoop-live-events` Web Lock streams and passes events to the other tabs. It closes when the last subscriber of the tab unmounts. Types are in `LIVE_EVENTS` (`services/liveEvents.js`). The event carries no data: read the resource again. Rules in `CLAUDE.md` (Real-time updates).
```jsx
useLiveEvent(LIVE_EVENTS.SIDECAR_CHECKED_IN, (e) => e.id === id && refresh(id))
```

### `useClipboardBlock()`
Mounted once in `App.jsx`. While `/serverinfo` reports `disable_clipboard_copy_cut`, it blocks `copy`, `cut`, `beforecopy` and `beforecut` on the whole document and shows one error toast per 2 s, as CLJS `events/clipboard.cljs`. Do not mount it again.

### `useCountdown(expireAt)`
Display-only countdown against a shared 1 Hz clock (`utils/tick.js`), which is reference-counted
so N countdowns cost one interval. Returns `{ remainingMs, label, expired }`; `label` is
`HH:MM:SS` above an hour and `MM:SS` below, or `null` when `expireAt` is null (persistent
credential). Expiry side effects belong to the owning store, not to this hook — see
`useNativeAccessStore`.
```jsx
const { label } = useCountdown(credential.expire_at)
```

### `useInfiniteScroll(onLoadMore, enabled = true)`
Returns a ref for a sentinel at the end of a list; `onLoadMore` runs when it scrolls into view. Pass `enabled = hasMore && !loading`, so a page that loads while the sentinel stays visible asks for the next one. Used by `/resources`.

### `usePaginatedConnections({ pageSize = 50 })`
Page-local paginated connection (resource role) option source with server-side search and infinite scroll — the data layer behind `ConnectionsMultiSelect` and the paginated Resource Role filter. Each call site gets independent state.
```jsx
const roles = usePaginatedConnections({ pageSize: 50 })
// roles.options, roles.items, roles.loading, roles.hasMore, roles.searchValue
// roles.setSearch(term), roles.loadMore(), roles.ensureLoaded(), roles.reset()
```
Returns `{ options ([{value,label,iconUrl}]), items, loading, hasMore, searchValue, setSearch, loadMore, ensureLoaded, reset }`. `items` is the raw connection rows behind `options`, for call sites that need more than an id and a name — filtering the picker by access mode or subtype (`pages/Features/AccessRequest/components/ResourceRolesSelect.jsx`), or keying options by name (`ConnectionNamesMultiSelect`). Only the pages loaded so far are in it. `iconUrl` is the connection-type icon (`useConnectionIconGetter`) for renderers that show it — `AsyncValueFilter` does, `PaginatedMultiSelect` ignores it. Search is debounced 300ms and only hits the server for an empty term or >2 chars.

---

## Stores (`src/stores/`)

One Zustand store per concern — **the filesystem is the source of truth**
(`ls src/stores/`); store names describe their responsibility. Check the
directory before creating a new store.

Access store state outside React (e.g., inside another store action):
```js
useAuthStore.getState().isAuthenticated
```

Non-obvious notes only:

- `useUserStore` — the signed-in user and the org's plan.
  `installLicense(payload)` is one operation on purpose: the moment the `PUT`
  lands the plan has changed server-side, and every gate reading `isFreeLicense`
  or `licenseFeatures` is stale until `/serverinfo` is re-read. Doing the two
  steps apart is how a screen navigates on the old plan. It answers
  `{ ok: false, message }`, `{ ok: true, needsReload: true }` (license live,
  `/serverinfo` did not answer — reload rather than trust the store) or
  `{ ok: true }`. `features/ProtectionProfiles/AddLicenseModal` still runs the
  sequence inline and is the next caller to adopt it.
- `useBridgeStore` — wraps `window.hoopDispatch` re-frame bridge calls; never
  call `hoopDispatch` from a component (rule in `CLAUDE.md` "Re-frame Interop").
  Current methods: `refreshLegacyUser()`, `syncPrimaryConnectionFromUrl()`.
  Snackbars are NOT bridged — use `showSnackbar` from `@/utils/snackbar`.
- `useNativeAccessStore` — the native-access credential lifecycle (start flow,
  request, resume after review, disconnect, revoke) plus `activeByName`, fed by
  `GET /connection-credentials`. Owns session expiry: it subscribes to
  `utils/tick.js` while any credential is bounded, so the "session expired"
  toast fires exactly once and still fires with the drawer closed. Deliberately
  does NOT persist to localStorage — the server is authoritative and the CLJS
  key (`hoop-native-client-access`, EDN) must never be touched from React.
- `useNativeConnectionsStore` — the drawer's own state: open/closed, search
  query, expanded row, and the list of natively-connectable roles. Loads the
  non-paginated `/connections` because the paginated one applies an RBAC join
  that can hide visible rows, and neither can filter on `access_mode_connect`.
- `useConfigStatusStore` — sidebar setup-checklist snapshot, admin only. One
  call to `GET /orgs/onboarding`; never derive the checks client-side. Refreshes
  on navigation, on window focus and on the `hoop:session-executed` DOM event
  from the CLJS terminal — no timers. Resets itself on logout (subscribes to
  `useAuthStore`), and every read is scoped by `forUserId`.
- `usePendingApprovalsStore` — the sidebar's pending approvals count. One call
  to `GET /approvals/count?status=PENDING`; never count the list. Read on
  navigation, window focus and `review.created` (with
  `experimental.review_notifications` on) (`layout/Sidebar/usePendingApprovalsCount`,
  called once in `GatewayLayout` for both sidebars) and after every `decide`;
  never while the sidebar is collapsed. Resets on logout.
- `useSidecarStore` — the fleet (`sidecars`, `fetchSidecars`, `createSidecar`,
  `updateSidecar`, `patchSidecar`, `deleteSidecar`) and the one record `/sidecars/:id` reads
  (`selected`, `selectedId`, `selectedError`, `selectedLoading`, `fetchSidecar`,
  `clearSelected`). `createSidecar` returns the response with the one-time token
  and keeps none of it. `updateSidecar(nameOrId, configuration)` replaces the
  whole configuration document and returns `{ ok, error }` instead of throwing,
  so a listener form can put the gateway's message next to the field.
  `patchSidecar(nameOrId, configuration)` is a shallow top-level merge: only the
  keys sent change, so a nested block such as `audit` travels whole. Both commit
  through `written()`, which writes the document into the list and moves the
  list and refresh counters; `selected` and `selectedRequestId` move only when
  the written sidecar is the one on screen. Three generation counters (list,
  selected, refresh) drop a response that arrives after its resource moved on.
  `reset()` runs on logout through an `useAuthStore` subscription and moves
  `session`, so a write that answers after logout commits nothing.
  The selected record needs **both** of its flags, and a page checks both:
  `selectedId !== id` catches the frame between a URL change and the effect that
  refetches — a loading flag alone still reads "idle" there and paints the
  previous sidecar under the new URL — while `selectedLoading` covers the request
  itself, without which a slow response renders an empty body. `clearSelected` belongs in the effect cleanup of every
  page that reads the slot — the details page and the listener form — so a
  revisit cannot open on a record minutes old, or on one already deleted.
  `owners` (`[{ email, matched }]`, null until loaded), `ownersLoading`, `ownersError`,
  `fetchOwners(nameOrId)` and `saveOwners(nameOrId, emails)` (`{ ok, owners, error }`) hold
  the owners of that record; `clearSelected` drops them.
- `useConnectionsMetadataStore` — loaded once at app start (`App.jsx`); feeds
  credential field schemas + connection icons; `load()` is idempotent.
- `useJiraPromptStore` — the Jira prompt gate (`features/JiraPromptGate`), the
  React port of the CLJS runtime prompt. A caller runs `load(connectionName)`
  before it runs something on a resource: `{ needed: false, fields }` means add
  `fields` to the request now, `{ needed: true }` means open `<JiraPromptGate>`,
  whose `onSubmit` gets `{ jira_fields }`, and `null` means a newer load replaced
  this one. CMDB picks go in `jira_fields` too; the gateway reads nothing else.
  The pure parts (`cascade.js`, `jiraFields.js`) are tested against fixtures the
  CLJS code writes (`npm --prefix ../webapp run fixtures:jira`). Resets on logout.
- `useParallelModeStore` (`features/ParallelMode`) — Parallel Mode for the
  Runbooks runner and the Web Terminal. A host page renders
  `<ParallelModeButton source hostRole>`, `<SelectionModal>` and
  `<ExecutionSummary>`; on run it calls `prepare()` (reads each role again,
  pre-fails Jira and required-metadata roles) and then
  `start({ ...batch, send })`, where `send(role, { batchId, signal })` posts one
  request and resolves to the gateway reply. `isParallelActive(state)` is true
  from two roles. Resets on logout.
- `features/RunWorkspace` — the parts the Runbooks runner and the Web Terminal
  share: `OutputPanel`, `MetadataPanel`, `RolePicker` (`isValid` picks the
  roles), `RequiredMetadataModal`, the analyzer and requirements overlays,
  `usePaneSize` (no `storageKey` keeps the size for the page only) and
  `useDarkMode`. Each page keeps its own store and passes the state in.
- `useActivationStore` (`features/ActivationJourney`) — the activation banner
  above a run's output, ported from the CLJS terminal banner. A host page
  renders `<TerminalBanner connection subtype executed>` and calls `advance()`
  after each run. `terminalBanner()` (`activation.js`) decides the variant;
  `buildCards`, `<FeatureCards>` and `useFeatureCta(surface, roles)` are shared
  with the resource setup success step. The dismiss key is the CLJS one.
  Resets on logout.

---

## Services (`src/services/`)

One Axios service file per API domain — **the filesystem is the source of
truth** (`ls src/services/`). Check the directory before creating a new file;
when adding one, follow the pattern in `services/agents.js`.

Non-obvious notes only:

- `api.js` — the base Axios instance (Bearer-token interceptor, renewed token
  from `X-New-Access-Token`; a 401 with the current token → saved URL + logout,
  one with a stale token of the same account → retried once). Every other
  service imports it; never call axios directly.
- `analytics.js` — Segment, not a gateway API: `identify()` and `track(event, props)`. Send events through `useUserStore.trackEvent`, which checks `analytics_tracking`; names live in `EVENTS`
  wrapper; the write key is a build-time define (see the env table in
  `README.md`).
- `sentry.js`, `clarity.js` — not gateway APIs. Started once by `useUserStore.initMonitoring` after `/serverinfo`, with the CLJS gates: Sentry only while `analytics_tracking` is off, Clarity only while it is on and never on localhost, the demo hosts or the `hoopdev` org.
- `orgs.js` — `POST /orgs/invitations` (`accept` or `decline`), for `features/OrgInvitationDialog` (mounted in `GatewayLayout`).
- `accessRequests.js` — `/access-requests/rules`. `list()` deliberately sends no
  `page_size`: the handler defaults it to 0 and reads 0 as "no pagination", so
  every rule comes back (still inside the `{ pages, data }` envelope). Rule names
  are user-defined and travel in the path — every interpolated one is encoded.
- `attributes.js` — `list(params)` is paginated (`page`, `page_size`); the
  gateway caps `page_size` at 100. `listAll()` walks the pages and returns the
  complete array — use it for pickers that drive a full-replace write, where a
  truncated list would silently drop associations the admin never saw.
- `connections.js` — both `getConnections()` (full list — only for resolving
  every `connection_ids → name`, e.g. list displays) and
  `getConnectionsPaginated({page,pageSize,search,connectionIds})` for
  infinite-scroll dropdowns.
- `eventRouting.js` — normalizes the backend's snake_case JSON to camelCase at
  the service boundary.
- `sidecars.js` — `/sidecars`. Returns raw Axios promises; `useSidecarStore` unwraps
  them. `create({ name })` is the only call that returns the
  token (`hsc_…`); it is stored hashed and never shown again, so the wizard keeps it
  in component state. **The control plane owns the configuration**: `configuration` is
  the `daemon.Config` it stores for that sidecar and serves back on the handshake and
  on every poll, not something the sidecar reports. Creating without one stores an
  empty document; the sidecar then seeds the plane with its own config file on the
  first handshake (`importLocalConfig`), which is the connect journey the wizard
  prints. Once the plane holds listeners that seed is refused with a 409, so the
  first listener written from the UI takes the document over for good.
  `list()` is `GET /sidecars?view=summary`: a list item holds a summary of each
  document (listener names and protocols, rule names, the analyzer section), never
  the stored document. Read it with `get` before a write.
  `update(nameOrId, configuration)` is `PUT /sidecars/:nameOrID`, which **replaces the
  whole document** — there is no per-listener endpoint and no ETag, so authoring is a
  read-modify-write and two admins editing at once means the second write wins
  silently.
  `pages/Sidecars/listeners.js` is that read-modify-write. `formToListener` spreads
  the listener it was opened with and writes only its own `OWNED_KEYS`, because the
  form renders no `guardrails`, `mask` or `opa` and every one of them has three
  meanings: absent inherits, `[]` or `{}` opts out, non-empty overrides. Rebuilding
  the object instead of spreading it would flatten all of that, and the document is
  decoded with `DisallowUnknownFields` three times over, so a dropped key is silent
  data loss rather than an error. A listener is addressed by its POSITION: it is an
  element of the configuration JSON, has no id, and its name is editable.
  The UI says nothing about restarts. The daemon does need one for a listener change
  (`reload.go:167` — rules hot-swap, topology does not), but the product's intent is
  that the plane orchestrates the sidecar, so that is recorded as a comment in
  `pages/Sidecars/useListenerEditor.js` rather than shown to an admin.
  Editing is one full page, `/sidecars/:id/listeners/*` — the modal that was wired
  beside it for comparison is gone. The route keys on `listenerLabel(listener, index)`,
  which falls back to `listener[i]` exactly as the daemon's `displayName` does, so a
  listener that never named itself is still reachable and reads the way its own audit
  rows do.
  `components/FeatureAccordions.jsx` is the expanded row and the card's Features
  block: one accordion per feature (AI Analyzer, Data Masking, Guardrails) listing what
  the lane RESOLVES to, each rule marked Listener, Inherited or Control plane. Without
  a listener it reads the sidecar's top-level defaults. `pages/Sidecars/features.js`
  builds those rows. Those rules appear nowhere else in the app, which is what the
  expansion is for; certificate paths and codec switches are the form's job and were
  deliberately left out.
  `components/FeatureRules.jsx` wraps the accordions with their Add and Edit and owns
  the two dialogs: `sections/RulePickerModal.jsx` binds existing rules (one PUT per
  changed rule, the whole `sidecar_targets` set each time; `pages/Sidecars/rules.js`
  does the target math) and `sections/RuleFormModal.jsx` opens the sidecar rule forms
  (`Sidecar*Fields` + `useSidecar*Editor` under each rule page's `Create/`) with this
  sidecar or listener preselected. Nothing renders in config-file mode.
  `pages/Sidecars/resolve.js` is the one port of `Config.resolve`, and both the Features
  chips (`config.js`) and the expanded row read it. Guardrail `rules` absent — **or
  `null`, which is what commenting them out in YAML leaves** — inherits, `[]` runs none,
  a non-empty list concatenates with the listener's own first. Mask turns on the
  PRESENCE of the `rules` key, `[]` and `null` included: `MaskConfig.Rules` is a
  `json.RawMessage`, so the daemon's `len(o.Rules) > 0` counts BYTES, and the two bytes
  of `[]` are not the nil slice. Reading it as "a non-empty list replaces" reported
  masking on a lane that had switched it off. `opa: {}` drops an inherited endpoint.
  `pages/Sidecars/status.js` turns `last_seen_at` and `config_state` into the badge:
  Waiting (never checked in), Connected (applied, unknown, or nothing served yet),
  Applying, Not applied, Config refused and Restart needed; `configState` is the
  details card's Configuration row, with `last_error` under refused and restart. A
  stale timestamp still reads Connected with its relative last-seen time: there is no
  Offline, and that time beside the badge is what says a sidecar stopped calling.
  `getOwners(nameOrId)` / `putOwners(nameOrId, emails)` are `/sidecars/:nameOrId/owners`;
  `pages/Sidecars/owners.js` holds the form checks and `sections/OwnersRow.jsx` the row.
- `sessions.js` — `list(params)`. **`limit` does not make the call cheap**: the
  gateway always runs an unbounded `COUNT(*)` (joined against reviews) to fill
  `total` before applying the limit, so `{ limit: 1 }` costs the same as a full
  page. Never use it as an existence probe.
- `onboarding.js` — `GET /orgs/onboarding`, admin only. The gateway computes the
  whole setup checklist in one query; backs `useConfigStatusStore`.
- `reports.js` — `/reports/sessions` takes `YYYY-MM-DD` dates only and `end_date`
  is **exclusive** (the gateway compares against midnight *starting* that day, so
  send tomorrow to include today). Never send `group_by`.
- `reviews.js` — `/reviews` returns a bare array, accepts **no query params** and
  is unbounded; fetch it once and filter client-side.
- `userGroups.js` — `list()` returns a bare string array, sorted, unioning the
  identity side (users, service accounts, API keys, AI agents) with the
  `access_control` plugin config. Empty organizations get `[]`; older gateways
  can return `null`, so callers still coalesce.
- `users.js` — `list()` returns every user as a plain array, for pickers that
  filter client-side. `listPaginated({ page, pageSize, email, status })` sends
  `page`/`page_size`, which switches `GET /users` to the `{ pages, data }`
  envelope; `email` matches a part, ignoring case. For admins and auditors
  each user carries `last_login_at`, `null` when no sign-in was recorded.
  `getSlackLink()` and `createSlackLinkCode()` are the user's own Slack link
  (`/users/self/slack/link`); `features/SlackConnect` owns them.
- `aiSessionAnalyzer.js` — `getProvider()` answers **404 when the org never
  configured a provider**; that is "not set up", not an error. Rule names are
  user-supplied path segments, so every interpolation is `encodeURIComponent`d.
- `accessRequests.js` — `list()` omits `page_size`, which the gateway reads as
  "no pagination"; the response is the `{ pages, data }` envelope regardless.

---

## Utils (`src/utils/`)

Pure helpers with no React or Mantine dependency. `snackbar.jsx` is documented under Notifications below.

### `makeRowOps({ rows, setRows, factory, filterFn })`
Row operations for editable rule tables (Jira Templates, Guardrails). Rows are plain objects with a stable `id` and a `selected` flag; the table owns the array through a `setRows` state setter. Deleting the last row reseeds a blank one via `factory`, so a table is never left with nothing to type into. Pass `filterFn` only when several tables render disjoint subsets of one shared rows array — select/delete then touch only the rows that table actually shows. Pairs with `RuleTableControls`.
```jsx
import { makeRowOps } from '@/utils/rowOps'

const ops = makeRowOps({ rows, setRows, factory: createEmptyRow })
// ops.visible, ops.allSelected
// ops.patchRow(id, patch), ops.toggleSelect(id), ops.toggleAll()
// ops.deleteSelected(), ops.addRow(transform?)
<SimpleTable.Tr key={row.id}>…</SimpleTable.Tr>
```
Returns `{ visible, allSelected, patchRow, toggleSelect, toggleAll, deleteSelected, addRow }`. `addRow(transform)` applies `transform` to the fresh row before appending (used to pre-fill a type/value).

### `connectionPolicy.js`
Connection-shape rules the gateway doesn't express in `connections-metadata.json`, kept in one file so they don't scatter across pages. Each predicate takes a connection object (or `{ type, subtype }`) and mirrors a CLJS predicate — the source is cited inline next to each set.
```js
import { canOpenWebTerminal, canHoopCli, canAccessNativeClient } from '@/utils/connectionPolicy'

canOpenWebTerminal(connection) // browser terminal — what an access request of type "command" runs against
canHoopCli(connection)         // reachable with `hoop connect` (everything but custom RDP)
canAccessNativeClient(connection) // command-palette native-client flow
canTestConnection({ type, subtype }) // Test Connection action
canRunRunbooks(connection)     // Runbooks runner role picker: runbooks enabled, no TCP, SSH or HTTP proxy
supportsAwsIam(subtype)        // AWS IAM Role auth (postgres/mysql only)
isFreeFormCustomSubtype(subtype) // free-form credentials editor
```
`canAccessNativeClient` uses a deliberately narrower HTTP-proxy set than `canOpenWebTerminal` — the command palette has never offered the native-client flow for `mcp`/`mcpproxy`. Don't unify the two sets without deciding what that menu should show.

- `connectionCredentials.js` — native-access credentials, kept separate from
  `connections.js` (connection CRUD). `listActive()` hits
  `GET /connection-credentials`, which is secret-less; `get()` is the only call
  that returns a plaintext secret, so it runs on demand when a row is expanded.

### `license.js`
Shared by the shell's `LicenseBanner` and the license settings page.
```js
import { LICENSE_STATUS, formatLicenseDate, daysUntilExpiration } from '@/utils/license'

LICENSE_STATUS.VALID | .EXPIRED | .INVALID  // /serverinfo license_info.status
formatLicenseDate(1785333321)               // "Jul 29, 2026"
daysUntilExpiration(1785333321)             // whole days left, negative once past
```
Branch on `license_info.status`, never on a local `expire_at` comparison — the
gateway decides expiry against its own clock, which is the clock that actually
blocks sessions. `daysUntilExpiration` is only for the "expires in N days"
countdown while the status is still `valid`.

### `csv.js`
CSV export for tables. Used by Users → Export CSV.
```js
import { toCSV, downloadCSV } from '@/utils/csv'

downloadCSV('hoop-users-2026-10-23.csv', toCSV(['Name', 'Email'], [['Doe, John', 'j@x.com']]))
```
`toCSV` writes RFC 4180 (quotes for comma, double quote, line break; CRLF), a UTF-8 BOM for Excel, and a leading `'` on cells that start with `=`, `+`, `-`, `@` (ASCII or full-width), tab, CR or LF (CSV injection). `null`/`undefined` become empty cells.

### `support.js`
Opens the same destination as "Contact support" in the header user menu.
```js
import { openSupport, GITHUB_DISCUSSIONS_URL } from '@/utils/support'

openSupport('I want to renew my hoop license')
```
Delegates to `useUserStore.showIntercomMessage`, which boots Intercom when the
app-boot init was skipped or shut down, and falls back to the public GitHub
discussions board when it is unavailable (analytics off, widget blocked). Use it
for any support entry point outside the user menu — that one already has
Intercom's launcher listener bound to its `#intercom-support-trigger` id.

---

## Notifications — `showSnackbar`

Use the `showSnackbar` helper from `@/utils/snackbar`. Rules (never
`@mantine/notifications`, single `<Toaster>` in `App.jsx`, never via the CLJS
bridge): see `CLAUDE.md` "Snackbars / Toasts".

```js
import { showSnackbar } from '@/utils/snackbar'

showSnackbar({ level: 'success', text: 'Agent deleted.' })
showSnackbar({ level: 'error',   text: 'Failed to delete agent.', description: err.message })
showSnackbar({ level: 'info',    text: 'Heads up.' })
showSnackbar({ level: 'warning', text: 'Saved, with a caveat.', description: reason })

// Error toasts can expand to show a `details` panel (object → key/value lines)
showSnackbar({
  level: 'error',
  text: 'Validation failed.',
  details: { field: 'name', reason: 'required' },
})

// Buttons under the text; a click dismisses the toast. The first is the primary one.
showSnackbar({
  text: 'Approval request',
  description: 'maria · pg-prod · One-time access',
  actions: [{ label: 'Open', onClick: open }],
  duration: 20000,
})
```

Error toasts auto-dismiss after 10 seconds (mirrors v1); other levels use sonner's
default.

---

## Icons

Always `lucide-react`. Never `@tabler/icons-react` or any other library.
```jsx
import { Trash2, Plus, Zap, TriangleAlert } from 'lucide-react'
```
