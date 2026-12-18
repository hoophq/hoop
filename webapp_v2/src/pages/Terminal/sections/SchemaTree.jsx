import { useState } from 'react'
import { Box, Group, Loader, Stack, Text } from '@mantine/core'
import { ChevronDown, ChevronRight, Database, File, FolderClosed, FolderOpen, Table } from 'lucide-react'
import { columnsKey, emptyState, loadingText, schemaShape } from '../schema'
import { useTerminalSchemaStore } from '../schemaStore'
import classes from '../Terminal.module.css'

const treeId = (...parts) => parts.join('-')

function moveFocus(tree, from, pick) {
  const items = [...tree.querySelectorAll('[role="treeitem"]')]
  const index = items.indexOf(from)
  const next = pick(items, index)
  if (next) next.focus()
}

// Arrow keys, Home, End, Enter and Space, as the CLJS tree navigation.
function onTreeKeyDown(event, { expanded, onToggle, parentId }) {
  const tree = event.currentTarget.closest('[role="tree"]')
  const item = event.currentTarget
  const handlers = {
    ArrowDown: () => moveFocus(tree, item, (items, i) => items[i + 1]),
    ArrowUp: () => moveFocus(tree, item, (items, i) => (i > 0 ? items[i - 1] : null)),
    ArrowRight: () => {
      if (expanded) moveFocus(tree, item, (items, i) => items[i + 1])
      else onToggle?.()
    },
    ArrowLeft: () => {
      if (expanded) onToggle?.()
      else if (parentId) tree.querySelector(`[data-tree-item-id="${CSS.escape(parentId)}"]`)?.focus()
    },
    Home: () => moveFocus(tree, item, (items) => items[0]),
    End: () => moveFocus(tree, item, (items) => items[items.length - 1]),
    Enter: () => onToggle?.(),
    ' ': () => onToggle?.(),
  }
  const handler = handlers[event.key]
  if (!handler) return
  event.preventDefault()
  event.stopPropagation()
  handler()
}

function TreeItem({ id, parentId, level, setsize, posinset, expanded, label, ariaLabel, icon: Icon, bold, busy, chevron = true, onToggle, focusedId, onFocusItem }) {
  return (
    <Box
      role="treeitem"
      className={classes.treeRow}
      data-tree-item-id={id}
      data-busy={busy || undefined}
      tabIndex={focusedId === id ? 0 : -1}
      aria-level={level}
      aria-setsize={setsize}
      aria-posinset={posinset}
      aria-expanded={expanded === undefined ? undefined : expanded}
      aria-label={ariaLabel}
      onClick={onToggle}
      onFocus={() => onFocusItem(id)}
      onKeyDown={(e) => onTreeKeyDown(e, { expanded, onToggle, parentId })}
    >
      {Icon && <Icon size={12} className={classes.treeIcon} aria-hidden />}
      <Text size="xs" fw={bold ? 700 : 500} truncate>
        {label}
      </Text>
      {chevron && (expanded ? <ChevronDown size={12} aria-hidden /> : <ChevronRight size={12} aria-hidden />)}
    </Box>
  )
}

function Loading({ text }) {
  return (
    <Group gap="xs" pl="xsAlt" pb="xsAlt" wrap="nowrap">
      <Text size="xs" fs="italic">
        {text}
      </Text>
      <Loader size={12} />
    </Group>
  )
}

function ErrorText({ children }) {
  return (
    <Text size="xs" c="red" fw={500} ml="xsAlt" mb="xsAlt">
      {children}
    </Text>
  )
}

function Empty({ kind, forDatabase }) {
  const { title, text } = emptyState(kind, { forDatabase })
  if (forDatabase) {
    return (
      <Stack gap={0} px="xsAlt" pt={4} pb="xsAlt">
        <Text size="xs" fw={700}>
          {title}
        </Text>
        <Text size="xs" fw={300}>
          {text}
        </Text>
      </Stack>
    )
  }
  return (
    <Stack gap="xsAlt" align="center" ta="center" py="xlAlt">
      <Text size="sm" fw={500}>
        {title}
      </Text>
      <Text size="xs" fw={500}>
        {text}
      </Text>
    </Stack>
  )
}

function Columns({ columns, parentId, tree }) {
  const id = treeId(parentId, 'columns')
  const open = tree.isOpen(id, false)
  return (
    <Box pl="xsAlt">
      <TreeItem
        id={id}
        parentId={parentId}
        level={4}
        expanded={open}
        label="Columns"
        ariaLabel="Columns"
        icon={open ? FolderOpen : FolderClosed}
        onToggle={() => tree.toggle(id, false)}
        {...tree.focus}
      />
      {open && (
        <Box role="group" pl="xsAlt">
          {columns.map((column, index) => {
            const fieldId = treeId(id, 'field', column.name)
            const fieldOpen = tree.isOpen(fieldId, false)
            return (
              <Box key={column.name}>
                <TreeItem
                  id={fieldId}
                  parentId={id}
                  level={5}
                  setsize={columns.length}
                  posinset={index + 1}
                  expanded={fieldOpen}
                  label={column.name}
                  ariaLabel={`Field: ${column.name}, type: ${column.type}`}
                  icon={File}
                  onToggle={() => tree.toggle(fieldId, false)}
                  {...tree.focus}
                />
                {fieldOpen && (
                  <Text size="xs" fs="italic" pl="smAlt" mb="xsAlt">{`(${column.type})`}</Text>
                )}
              </Box>
            )
          })}
        </Box>
      )}
    </Box>
  )
}

function Tables({ tables, database, schema, parentId, tree }) {
  const columns = useTerminalSchemaStore((s) => s.columns)
  const loadColumns = useTerminalSchemaStore((s) => s.loadColumns)
  return (
    <Box pl="xsAlt">
      {tables.map((table, index) => {
        const id = treeId(parentId, 'table', table)
        const open = tree.isOpen(id, false)
        const entry = columns[columnsKey(database, schema, table)]
        const toggle = () => {
          if (!open) loadColumns({ database, schema, table })
          tree.toggle(id, false)
        }
        return (
          <Box key={table}>
            <TreeItem
              id={id}
              parentId={parentId}
              level={3}
              setsize={tables.length}
              posinset={index + 1}
              expanded={open}
              label={table}
              ariaLabel={`Table: ${table}`}
              icon={Table}
              busy={entry?.status === 'loading'}
              onToggle={toggle}
              {...tree.focus}
            />
            {open && (
              <Box role="group">
                {entry?.status === 'loading' && <Loading text="Loading columns..." />}
                {entry?.status === 'error' && <ErrorText>{entry.error}</ErrorText>}
                {entry?.status === 'success' && <Columns columns={entry.columns} parentId={id} tree={tree} />}
              </Box>
            )}
          </Box>
        )
      })}
    </Box>
  )
}

function Schemas({ schemas, database, parentId, level, tree }) {
  return schemas.map((schema, index) => {
    const id = treeId(parentId, 'schema', schema.name)
    const open = tree.isOpen(id, index === 0)
    return (
      <Box key={schema.name}>
        <TreeItem
          id={id}
          parentId={parentId}
          level={level}
          setsize={schemas.length}
          posinset={index + 1}
          expanded={open}
          label={schema.name}
          ariaLabel={`Schema: ${schema.name}`}
          icon={Database}
          onToggle={() => tree.toggle(id, index === 0)}
          {...tree.focus}
        />
        {open && (
          <Box role="group">
            <Tables tables={schema.tables} database={database} schema={schema.name} parentId={id} tree={tree} />
          </Box>
        )}
      </Box>
    )
  })
}

function DatabaseBody({ kind, database, entry, parentId, tree }) {
  if (kind === 'cloudwatch') {
    return (
      <Text size="xs" fw={500} ml="xsAlt" mb="xsAlt">{`✓ Selected log group: ${database}`}</Text>
    )
  }
  if (!entry || entry.status === 'loading') return <Loading text={loadingText(kind)} />
  if (entry.status === 'error') return <ErrorText>{entry.error}</ErrorText>
  if (kind === 'dynamodb') return <Columns columns={entry.columns || []} parentId={parentId} tree={tree} />
  if (!entry.schemas.length) return <Empty kind={kind} forDatabase />
  if (kind === 'mysql') {
    const [first] = entry.schemas
    return <Tables tables={first.tables} database={database} schema={first.name} parentId={parentId} tree={tree} />
  }
  return <Schemas schemas={entry.schemas} database={database} parentId={parentId} level={2} tree={tree} />
}

function Databases({ rootId, tree }) {
  const kind = useTerminalSchemaStore((s) => s.kind)
  const databases = useTerminalSchemaStore((s) => s.databases)
  const openDatabase = useTerminalSchemaStore((s) => s.openDatabase)
  const byDatabase = useTerminalSchemaStore((s) => s.byDatabase)
  const toggleDatabase = useTerminalSchemaStore((s) => s.toggleDatabase)
  return databases.map((database, index) => {
    const id = treeId(rootId, 'db', database)
    const open = openDatabase === database
    const entry = byDatabase[database]
    return (
      <Box key={database}>
        <TreeItem
          id={id}
          parentId={null}
          level={1}
          setsize={databases.length}
          posinset={index + 1}
          expanded={open}
          label={database}
          ariaLabel={`Database: ${database}, ${open ? 'expanded' : 'collapsed'}`}
          bold
          busy={entry?.status === 'loading'}
          chevron={kind !== 'cloudwatch'}
          onToggle={() => toggleDatabase(database)}
          {...tree.focus}
        />
        {open && (
          <Box role="group">
            <DatabaseBody kind={kind} database={database} entry={entry} parentId={id} tree={tree} />
          </Box>
        )}
      </Box>
    )
  })
}

// Expanded state of the nodes below a database, which the store does not keep.
// Tab reaches the tree on the last focused item, else on the first one.
function useTreeState(firstId) {
  const [open, setOpen] = useState({})
  const [focusedId, setFocusedId] = useState(null)
  return {
    isOpen: (id, fallback) => open[id] ?? fallback,
    toggle: (id, fallback) => setOpen((o) => ({ ...o, [id]: !(o[id] ?? fallback) })),
    focus: { focusedId: focusedId ?? firstId, onFocusItem: setFocusedId },
  }
}

export default function SchemaTree({ roleName }) {
  const kind = useTerminalSchemaStore((s) => s.kind)
  const status = useTerminalSchemaStore((s) => s.status)
  const error = useTerminalSchemaStore((s) => s.error)
  const databases = useTerminalSchemaStore((s) => s.databases)
  const schemas = useTerminalSchemaStore((s) => s.schemas)
  const shape = schemaShape(kind)
  const rootId = `tree-${roleName}`
  const first = shape === 'schemas' ? schemas[0] && treeId(rootId, 'schema', schemas[0].name) : databases[0] && treeId(rootId, 'db', databases[0])
  const tree = useTreeState(first)

  let body
  if (!shape) {
    body = <Text size="xs">{"Couldn't load the schema"}</Text>
  } else if (status === 'loading' || status === 'idle') {
    body = <Loading text="Loading schema" />
  } else if (status === 'error') {
    body = (
      <Text size="xs" c="red" py="smAlt">
        {error}
      </Text>
    )
  } else if (shape === 'schemas') {
    body = schemas.length ? (
      <Schemas schemas={schemas} database={null} parentId={rootId} level={2} tree={tree} />
    ) : (
      <Empty kind={kind} />
    )
  } else {
    body = databases.length ? <Databases rootId={rootId} tree={tree} /> : <Empty kind={kind} />
  }

  return (
    <Box role="tree" aria-label="Database schema tree">
      {body}
    </Box>
  )
}
