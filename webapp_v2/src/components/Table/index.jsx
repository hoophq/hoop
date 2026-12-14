import { useContext } from 'react'
import { Box } from '@mantine/core'
import classes from './Table.module.css'
import { RowContext, TableContext } from './context'
import { rowOwnsClick } from './rowClick'

const CONTROLS = ['checkbox', 'toggle']

/**
 * The app's table. Rows are items (a Resource, a Guardrail, an Agent, a
 * session) and a cell holds anything: a name with a description, badges,
 * an avatar, a switch, buttons, a menu. Its variations are props of this
 * one component, not other components:
 *
 * - a row that opens the item: `Table.Row onClick`
 * - selection: a checkbox column and `Table.Row selected`
 * - expandable rows: a `Table.Panel` right after its row
 * - no header: `header={false}`
 *
 * A short block of rows with no columns is `List`. Plain values inside a
 * row (an item's facts in its panel) are `SimpleTable`, which works only
 * inside a Table.
 *
 * `columns` is required: `{ key, label, width = 'minmax(0, 1fr)', align =
 * 'start', labelHidden, control }`. `width` is a CSS grid track:
 * `minmax(0, 2fr)` for the name, `max-content` for a badge, a switch or the
 * actions. `labelHidden` keeps the label for screen readers only (an actions
 * or a checkbox column). `control: 'checkbox'` (selection) or `'toggle'`
 * (a panel's chevron) sets that column's padding.
 *
 * Text in a cell is 14px; a `Text` with its own `size` keeps it. A cell goes to its column by key (`Table.Cell
 * column="status"`), not by order; a key that is not in `columns` throws.
 * Below the `sm` breakpoint the header goes and each row stacks its cells,
 * each under its column label (not the first labelled column's, which is
 * the item's name, nor a `labelHidden` one).
 */
function Table({ columns, header = true, className, children, ...props }) {
  if (!Array.isArray(columns) || columns.length === 0) {
    throw new Error('Table: `columns` must be a non-empty array of { key, label }. Rows with no columns are a List.')
  }
  const index = new Map(columns.map((column, i) => [column.key, i]))
  if (index.size !== columns.length || index.has(undefined)) {
    throw new Error('Table: every column needs a unique `key`.')
  }
  for (const column of columns) {
    if (column.control !== undefined && !CONTROLS.includes(column.control)) {
      throw new Error(`Table: column "${column.key}" has control "${column.control}"; use ${CONTROLS.join(' or ')}.`)
    }
  }
  // The item's own column (its name): a stacked row shows no label over it.
  const primary = columns.findIndex((column) => !column.labelHidden)

  return (
    <TableContext.Provider value={{ columns, index, primary }}>
      <Box
        role="table"
        className={className ? `${classes.root} ${className}` : classes.root}
        __vars={{ '--table-columns': columns.map((c) => c.width ?? 'minmax(0, 1fr)').join(' ') }}
        {...props}
      >
        {header && (
          <Box role="row" className={classes.header}>
            {columns.map((column, i) => (
              <Box
                key={column.key}
                role="columnheader"
                className={classes.headerCell}
                data-align={column.align ?? 'start'}
                data-control={column.control}
                __vars={{ '--table-cell-column': String(i + 1) }}
              >
                <span className={column.labelHidden ? classes.visuallyHidden : undefined}>{column.label}</span>
              </Box>
            ))}
          </Box>
        )}
        {children}
      </Box>
    </TableContext.Provider>
  )
}

function useTable(part) {
  const ctx = useContext(TableContext)
  if (!ctx) throw new Error(`${part} works only inside a Table.`)
  return ctx
}

/**
 * One item. `onClick` makes the whole row a target: a hover fill, a focus
 * ring, Enter and Space. A click on a control inside it (a button, a link,
 * a switch, a menu) stays the control's. `selected` fills it one gray step
 * darker. A plain table has no row selection for assistive technology, so
 * the row's checkbox carries the state.
 */
function Row({ onClick, selected, className, children, ...props }) {
  useTable('Table.Row')
  const interactive = typeof onClick === 'function'

  const handleClick = interactive
    ? (event) => {
        if (rowOwnsClick(event.currentTarget, event.target)) onClick(event)
      }
    : undefined

  const handleKeyDown = interactive
    ? (event) => {
        if (event.target !== event.currentTarget) return
        if (event.key === 'Enter' || event.key === ' ') {
          event.preventDefault()
          onClick(event)
        }
      }
    : undefined

  return (
    <Box
      role="row"
      className={className ? `${classes.row} ${className}` : classes.row}
      data-interactive={interactive || undefined}
      data-selected={selected || undefined}
      tabIndex={interactive ? 0 : undefined}
      onClick={handleClick}
      onKeyDown={handleKeyDown}
      {...props}
    >
      <RowContext.Provider value={true}>{children}</RowContext.Provider>
    </Box>
  )
}

/** One cell. `column` names its column; `align` overrides the column's. */
function Cell({ column, align, className, children, ...props }) {
  const { columns, index, primary } = useTable('Table.Cell')
  const i = index.get(column)
  if (i === undefined) {
    throw new Error(`Table.Cell: column "${column}" is not in the table's columns (${[...index.keys()].join(', ')}).`)
  }
  const spec = columns[i]
  const showLabel = i !== primary && !spec.labelHidden

  return (
    <Box
      role="cell"
      className={className ? `${classes.cell} ${className}` : classes.cell}
      data-align={align ?? spec.align ?? 'start'}
      data-control={spec.control}
      __vars={{ '--table-cell-column': String(i + 1) }}
      {...props}
    >
      {/* Shown, and read, only below `sm`, where the header is gone. */}
      {showLabel && <span className={classes.stackedLabel}>{spec.label}</span>}
      {children}
    </Box>
  )
}

/**
 * Content for the row before it, as wide as the table: the item's facts (a
 * SimpleTable), a form, a note. It is a row of its own with one cell, placed
 * right after its `Table.Row` (a sibling, not a child: inside a row it
 * throws), so a click in it is never the row's. Render it only while the row
 * is open; the toggle is a control in the row with `aria-expanded` and
 * `aria-controls` set to this id.
 */
function Panel({ className, children, ...props }) {
  const { columns } = useTable('Table.Panel')
  if (useContext(RowContext)) {
    throw new Error('Table.Panel goes right after its Table.Row, not inside it.')
  }
  return (
    <Box role="row" className={className ? `${classes.panel} ${className}` : classes.panel} {...props}>
      <Box role="cell" aria-colspan={columns.length} className={classes.panelCell}>
        {children}
      </Box>
    </Box>
  )
}

Table.Row = Row
Table.Cell = Cell
Table.Panel = Panel

export default Table
